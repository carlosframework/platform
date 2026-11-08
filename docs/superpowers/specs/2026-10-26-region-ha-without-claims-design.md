# Region HA without claims: N-box regions behind a load balancer

Design, 2026-10-26, **rev 6.5** (§7.5 DR-5, 2026-11-08): rev 6 APPROVED by Paul on 2026-10-26, plus his ruling N-HA7 the same day (a scope ruling, not a redesign: §2.1, §8.4, §13, §19). Astra rounds 1 to 3 are complete, and the review budget is spent (AGENTS.md, stopping rules). Branch `design-region-ha-no-claims`, cut from `origin/main` at ddf3b929. Nothing here is built.

This spec supersedes every claim-dependent part of "Region HA, spec 2: two-box regions" (`2026-10-15-region-ha-two-box-regions-design.md`, rev 21, cited **S2 §n**) and of spec 1 (`2026-10-04-region-ha-box-placement-design.md`, cited **S1 §n**). §16 lists what it reuses from S2, plan 2a (6834659c) and plan 2b (b1118925), and the removals this series owns. Line citations are to this worktree unless they name a module path.

**How it got here:**
- **Rev 2** answered Astra round 1 (66721809, **astra-1.N**) and a builder check (**builder-N**). A local copy is kept only on positive proof, a release marker in the lease object (§5), and expiry no longer lets another box acquire.
- **Rev 3** folded in Paul's N-HA4 and N-HA5.
- **Rev 4** answered round 2 (8e144c82, **astra-2.N**, partlies **astra-1.N r2**). It cut the moves and import design, automatic replacement on S3 loss, and the dependence on parked cleanup rows.
- **Rev 5** applied round 3 (`docs/superpowers/notes/reviews/ASTRA-FINDINGS-region-ha-no-claims-r3.md`, 11ad7337, **astra-3.N**) directly, with Paul's approval of 2026-10-26.
- **Rev 6** is a scope cut Paul approved on 2026-10-26. Duty handoff drew a P1 in all three rounds, so the duty-file transfer protocol is deleted, not fixed again (stopping rule 2). Duties stay in local registries, as today. One scan-and-import moves them when a box leaves (§7.4).
- **Rev 6.2** adds the approved N-HA14 serialized operator ASG Standby maintenance exception to §12.1 (Paul, 2026-11-01).
- **Rev 6.4** records T1/DR-4 planned termination: shutdown ordering, release budgets and the real-terminate witness (§9.9, 2026-11-08).
- **Rev 6.5** records DR-5: a departure finishes when no surviving box serves a departed box's pool, and departures finish within 3 minutes of proof (§7.5, 2026-11-08).

Under stopping rule 2, the families I2, I3 and I4 drew findings two rounds running. I2 and I4 are now stated as invariants, enforced in one place and checked by the simulation (§3.1). I3 drew a P1 in all three rounds, so rev 6 cuts its transfer protocol and restates I3 over the scan alone.

The fault families used below:
- **I1 to I4:** the invariants of §3.1;
- **moves:** §14;
- **infra:** §12;
- **budget:** §18;
- **H4:** placement inputs;
- **scope:** what the redefined switch touches.

| Finding | Family | Disposition | Where |
|---|---|---|---|
| astra-1.1 checksum proof absent in litestream v0.5.14 | I2 | Closed in r2: the release marker replaces checksums. | §5 |
| astra-1.2 expiry bypasses "never take over a hung box" | I1 | Closed in r2: expiry never lets another box acquire; skew bound. | §9.4, §9.7 |
| astra-1.3 r2 same-box recovery without an emptiness proof | I1 | Closed in r3: only after the agent stops the host's units and proves its cgroups empty; unproven layouts refused. | §9.6 |
| astra-1.4 r2 incomplete publish still "clean" | I2 | Closed in r3: clean means a complete publish. | §5.2, §8.4 |
| astra-1.5 r2 batched and daily classes miss H3 | I4 | **Declined;** Paul confirmed it as N-HA6. | §5.5 |
| astra-1.6 key producers, 1.11 unit records | I1 | Closed in r2. | §7.3, §6.1 |
| astra-1.7 once-timers, 1.8 r2 death before the first duty write | I3 | **Cut:** replaced by the termination scan. | §7.4 |
| astra-1.9 r2 the boot grace protects a box that already served | I4 | Closed in r3: lifecycle hook, 60 s grace. Pre-admission serving is astra-3.2. | §10 |
| astra-1.10 forwarded takeover | I4 | Closed in r2. | §6.4 |
| astra-1.12 r2, 2.3, 2.4, 2.5, 2.7, 2.8 moves and import | moves | Closed in r3 by scope cut: refusals and requirements only. | §14 |
| astra-1.13 rollback to a terminated box, 2.6 target security groups | infra | Closed. | §13, §12.1 |
| astra-1.14 hostname reuse, 1.15 held-lease backfill | I2 | Closed in r2. Backfill's authority is astra-3.3. | §5.3, §8.4 |
| astra-1.16 r2 mutations not budgeted | budget | Closed in r3. | §18 |
| astra-1.17 r2 HRW preference contradicts H4 | H4 | Closed in r3, except the app-spread input, which is astra-3.5. | §6.3 |
| astra-2.1 a failed marker PUT never reaches the retry path | I4 | Closed in r3: a persisted retry queue that expiry never discharges. | §5.2 |
| astra-2.2 A22 fires during a regional S3 outage | I4 | Closed in r3: A22 cut. | §9.5 |
| astra-2.9 dependence on parked cleanup rows | scope | Closed in r3 by P0, except `beginExecutableChange`, which is astra-3.6. | §16.3 |
| **astra-3.1** death before the first duty-file PUT strands duties | I3 | **Cut:** replaced by the termination scan. No duty files exist, so there is no first write to die before. | §7.4, §9.3 |
| **astra-3.2** service before lifecycle-hook admission | I4 | Accepted: until the hook completes on the full health predicate, a box is no one's serving peer and acquires no tenant lease, forwarded requests included. Witness added. | §4.3, §10 |
| **astra-3.3** backfill can publish a stale copy | I2 | Accepted: a one-time per-host migration with three conditions; ambiguous hosts are refused and stay out of HA. | §8.4 |
| **astra-3.4** the first slice lacks its prerequisites | I2, I3, moves | Accepted: the first slice switches on per host after migration and carries the migration, files, trio and the move and import refusals. Activation is refused during a move or import. | §19 |
| **astra-3.5** no input for `running[box].Apps` | H4 | Accepted: per-app awake counts in each box's headroom record; missing or stale counts as 0. | §6.3, §11 |
| **astra-3.6** `beginExecutableChange` gated by the HA switch | scope | Accepted: P0 drops the HA arm, keeps root-participation protection, and takes a census card. | §16.3 |
| **astra-3.7** `GroupBoxReference` already moved | scope | Accepted: §4.1 corrected, P0 item removed. | §4.1 |
| builder-1, builder-2 local reuse; builder-3 hairpin; builder-4 fan-out | I2; infra; budget | Closed in r2 and r3. | §5, §6.3, §12.4, §7.4 |

## 1. Intent

Part 1 of two: **a region's load balancer keeps serving when one box is killed.** The target is carloku.com's regions (IE, UK, US, AU), dev first. Each region runs a fixed-size group of N boxes, N ≥ 2, behind one Network Load Balancer. When a box is terminated, its instances come back on the others within a few minutes. A stream-class database loses about the last second of writes; other classes lose more (§5.5).

Out of scope: part 2 (stateless replicas of one app across boxes), autoscaling beyond a fixed-size group, cross-region failover (#251), and live moves, which are parked. Kubernetes or k0s was considered and rejected: two boxes cannot run an HA control plane, and it would replace the box runtime and change the self-hosted product.

## 2. Rulings

### 2.1 Paul's rulings

These stand from spec 1 and spec 2.

| # | Ruling |
|---|---|
| H1 | A box is dead when its Auto Scaling group has terminated it. |
| H3 | About 1 s of data loss on failover, stated plainly. |
| H4 | Place on the box with the most capacity. Spread an app's instances where possible. If nothing qualifies, unplaced and alert. |
| H5 | The per-region minimum box count is configurable: 1 by default, 2 where HA is sold. Scale-in only after drain. |
| H6 | Files durability follows the paid plan: continuous on the top plan, snapshots on the bottom one, as a per-app setting. `instance.key`, `report.token` and `<host>.env` always sync continuously. |
| H20 | The first HA release recovers hung boxes as well as lost ones. Each region's boxes run in a fixed-size Auto Scaling group with health checks. |
| H21 | One Network Load Balancer per region, TCP passthrough on 80 and 443, created with the region's existing EIP. |
| H22 | Every region runs the group, dev first. |
| H24 | IE's current box becomes a fixed platform box outside the group, with no tenants, and its own EIP for the relay and MX. |
| Roll order | Dev boxes, dev console, check, flagship boxes, flagship console. |
| N-HA1 | HA is built **without claims**. The Litestream S3 lease is the only single-writer guard. |
| N-HA2 | Replaces H25. Once every instance's DB and files are in S3, the old box joins the load balancer as an ordinary member. Its instances are slept one at a time and wake on the group boxes. The old box is removed once empty. IE's platform box stays outside the group. |
| N-HA3 | Failover is "a few minutes, lower is better", met **without shortening every lease**. Once EC2 confirms a box is terminated, a survivor takes over its leases at once. Superseded on timing by N-HA9: the takeover waits for the lease to expire until storage fencing exists. |
| N-HA4 | N-box offline moves and seed import join this plan series. Dev and the first test region may go HA with both refused. No carloku.com region retires its old box until both work in N-box regions. |
| N-HA5 | App files on the continuous (top-plan) class sync every 10 s. `instance.key`, `report.token` and `<host>.env` sync at about 1 s. |
| N-HA6 | Confirms A16 (2026-10-26): the cheaper replication classes stay available in HA regions and lose up to their interval on a failover, stated plainly. H3's ~1 s applies to the stream class. |
| N-HA7 | (2026-10-26, after P1a plan round 2) **P1a gives HA only to hosts born HA**: created after their region's HA activation, which the console stamps on the record (`ha: true`, from `CONSOLE_HA_REGIONS`). P1a migrates no existing host; existing hosts behave exactly as today. Migrating existing hosts is its own later slice: an operator-run, held, offline step (the host stopped and held on every box, verified, published, then released). |
| N-HA8 | (2026-10-27) **P1b is cut into slices.** The first, P1b-1, is takeover on confirmed termination, request-driven: no termination queue consumer, no scan, no duties. A born-HA host on a dead box otherwise never comes back, which is worse than a legacy host. |
| N-HA9 | (2026-10-27, after Astra rounds 1 and 2) **A survivor takes a terminated box's lock only once that lock has also expired.** A same-box re-take stays at expiry, as in P1a. An upload the dead process already sent can still land: `CompleteMultipartUpload` can run for minutes after S3 receives it, and replica and manifest keys carry no ownership generation. A time margin shorter than the lease is not defensible, and the 15-minute lease is the margin every legacy takeover and P1a's same-box recovery already rely on. Taking over sooner needs storage fencing, which is its own design. |

### 2.2 Author's calls

Each is the author's or the coordinator's. Paul can overturn any of them.

| # | Call | Reason |
|---|---|---|
| A1 | The local-copy rule (§5) and the expiry rule (§9.4) apply on every box with `CARLOS_REGION_HA`. Single-box regions keep today's behaviour until they turn it on. | The rules cost requests, and only multi-box regions need them. |
| A2 | **Release marker** (supersedes rev 1's A2). A graceful release overwrites the lease object with a "released" record. A box keeps its local DB and files only when that marker names it, the lifetime matches, and the local state is provably unchanged since it was written. Anything else is set aside and restored into a clean tree. | It is a positive proof with no checksum and no extra S3 request on the warm path, and it closes #199's local-copy half. |
| A3 | The lease owner string is `box/v1;ref=<ref>;iid=<instance id>;pid=<pid>`. | Litestream's default `hostname:pid` does not name the EC2 instance. |
| A4 | Boxes confirm terminations themselves, from the existing queue and `ec2:DescribeInstances`. One SQS long-poll per box is accepted (about $0.05 a month per box). | The box role holds both rights already. The console is one box in IE. |
| A5 | Takeover is per lease, at the first need after confirmation. There is no bulk pass. | Nothing lists a box's leases cheaply, and the first need comes within seconds. |
| A6 | The box that confirms a termination scans the region's locks, imports the wake state of every host the dead box held or released, and only then deletes the dead box's edges file (§7.4). | One import path for termination and drain. |
| A7 | A box learns a lease holder from the lease itself and from a peer's 503 header. Awake sets are not published. | No steady-state requests. |
| A8 | A cold wake goes to the box a clean release marker names, when that box is serving and eligible, so its proven copy is reused. Otherwise `ChooseRoomiest` over the cached eligible serving set chooses (H4). | Affinity only where reuse is proven; everything else follows H4. |
| A9 | The receiving box may forward once more, to the holder a 503 names, for a GET or HEAD with no body. The cross-region bounce, and a rare 503 for a POST during a membership change, are accepted. | Removes most stale-cache bounces without a new hop protocol. |
| A10 | Rendezvous hash (HRW) over a region's serving boxes is used only where nothing else picks a box: the duty owner and the starter of an instance with no holder and no releaser, such as a new always-on worker. | One deterministic actor, without a placement round trip. |
| A11 | While an instance is awake its duties belong to its lease holder. While it sleeps they belong to the box that released it. | Duties follow the copy that has the state. |
| A12 | Box roles `serve`, `drain` and `platform` are control objects set through an operator console door, with their own change-index scope. | Replaces plan 2a's roster roles. |
| A13 | The platform box adopts tenant records but never wakes a tenant, and it is not a load balancer target. | The console's local-registry reads keep working. |
| A14 | Region membership is "a verified box with a fresh edges file in that region". Auto Scaling membership is not an input, and nothing is enrolled. | Enrolment was the claim's. |
| A15 | `CARLOS_REGION_HA` stays the box switch, redefined claim-free, once P0 has removed the claim code that acts under it (§16.3). | It already gates plan 2a's claim-free parts. |
| A16 | H3's window applies to the stream replication class, whose local capture runs every second under HA. The batched and daily classes lose up to their interval, stated plainly, and are not refused (astra-1.5 declined). Confirmed by Paul as N-HA6. | Under H6 the class is the plan's choice. The capture cadence costs CPU, not S3. |
| A17 | Files sync is plan 1a's `hostfiles`, under the instance's hibernate prefix with one fixed generation. | Plan 1a's code without the claim's generations. |
| A18 | Spec 1's H7 (ticks are at least once) and H8 (`files_durability` defaults to `snapshot`) carry over. | Both are claim-free. |
| A19 | The old box drains before the EIP cut-over, and is then stopped, not terminated, until acceptance. | Rollback inside the window just starts it again. |
| A20 | The no-capacity refusal applies at create only. A wake of an existing instance is never refused for headroom: drain and platform ingress always forward to a serving peer. | An existing instance down is worse than an overfull box. |
| A21 | Each box redirects traffic it sends to its own region's ingress addresses to its local edge. | NLB hairpin connections fail when the client IP is preserved. |
| A22 | Cut in rev 4 (astra-2.2): automatic replacement of a box that has lost S3. | A later improvement (§9.5). |
| A23 | A launch lifecycle hook keeps a new box out of service until its health answer is ready. The ASG health-check grace is then 60 s. | A hang after first service is replaced within the few-minute bound (astra-1.9 r2). |

## 3. Model

Every box in a region adopts the tenant host records of its region whose pools the box serves, as today (`internal/provision/reconcile.go:443-457`), except records the serving boxes must not run (§6.1). An instance has no home box. It runs on whichever box holds its Litestream lease, and only there. A box that receives a request for a host it is not running either takes the lease and wakes the host, or forwards the request once to the box that holds it. A cold wake goes where the release marker proves a reusable copy, or else to the roomiest eligible box. A graceful sleep leaves a release marker in the lease object, naming the box and the exact state it released. Only that box, with that state untouched, may reuse its local copy. Every other wake restores from S3 into a clean tree. Another box may take a lease only from a release marker, or from an owner EC2 has confirmed terminated. Expiry alone is never enough. A hung box therefore keeps its instances down until its group terminates it. A sleeping instance's timers stay in the local registry of the box that released it, as today. When that box leaves, one scan of the region's locks imports them elsewhere from the wake state in S3.

### 3.1 Invariants

Each invariant is enforced in one place and checked by the seeded N-box simulation (§21.1), with a mutation check that must make the sweep fail. This is stopping rule 2's third option, which Paul approved on 2026-10-26 for families that drew findings two rounds running.

| # | Invariant | Enforced only in | Checked by |
|---|---|---|---|
| I1 | **Single writer.** At most one box runs an instance. A box must serve the instance's pool before it may acquire its lease; §6.2 and §6.3 apply within this precondition. Another box acquires its lease only from a release marker written by the previous holder, or after EC2 confirms the owner terminated. A box re-takes its own expired lease only with a cgroup-empty proof. | The HA acquire, one function (§9.4). | Sim I1 and I3. Mutations: expiry authorizes; `shutting-down` accepted; same-box without proof. |
| I2 | **Positive-proof local copy.** A box uses a local DB or files only when a clean release marker names it, its lifetime matches, the publish was complete, and the local state is unchanged since. The only other path that publishes local state is the one-time migration (§8.4), under its own three conditions. | The keep decision, one function (§5.3), and the migration gate (§8.4). | Sim I2 and I8. Mutations: keep without a marker; keep after an incomplete publish; migrate with two copies. |
| I3 | **Duty coverage.** An instance's duties run from the local registry of the box that holds its lease, or of the box that released or adopted it. When a box leaves, every host it held or released has its wake state imported by a live box. The loss is bounded by the ~1 s wake-state sync (N-HA5), as H3 states it for files. | The import function, one place, called by the termination scan and by drain completion (§7.4). | Sim I6. Mutations: skip the scan; match owners but not releasers; delete the edges file before the scan finishes. Witness: a box dies before any wake-state sync of a new timer. |
| I4 | **Failover bound.** A terminated or hung box's instances serve again within §9.8's bound. | Not by prose: the drills are G2's acceptance gate (§19, §21.2). | Dev drills, timed. Sim I5 for the logic. Witness: a hang just after first service reached by direct backhaul. |

## 4. Identity, lease owner and views

### 4.1 Box reference

Fixed boxes keep their status label. Group boxes use `g-` plus a hash of account and instance id (`groupReferenceOf`, already local in `internal/host/boxreference.go:91`). Each box publishes its signed identity record, `control/boxes/<ref>.json` (`internal/boxid/record.go:21-35`), at start when `CARLOS_REGION_HA` is on (`internal/host/boxrecord.go:163`).

### 4.2 Lease owner

Today the owner is litestream's `hostname:pid` (`litestream@v0.5.14/s3/leaser.go:52-65`), copied by `createLease` (`internal/lease/createlease.go:32`). The lease package sets it to `box/v1;ref=<ref>;iid=<instance id>;pid=<pid>` instead, taking the instance id from the identity document the agent already reads (`boxrecord.go:65-112`). The owner format ships unconditionally, since it changes nothing a reader acts on today.

The parser is strict. Old `hostname:pid` owners, tombstones (`moved:<id>`, `internal/lease/tombstone.go:45-47`) and anything else are never acted on by another box (§9.4).

### 4.3 Views

For any region r, a box's **view(r)** is the set of boxes whose edges file is no older than 15 minutes (`internal/boxchoice/policy.go:16-83`), with region r, the same placement and data bucket, and the deployment's secrets-key fingerprint. Every box folds every region's edges files already (`internal/edge/homemap.go:464-527`, `:791-867`), so a view costs nothing new.

**serving(r)** is view(r) minus boxes whose role is `drain` or `platform`, and minus any box not yet **admitted** (astra-3.2). A box publishes role `booting` until its lifecycle hook has completed on the full health predicate (§10), or, for a fixed box, until that predicate first holds. Until then it is no one's serving peer, and it refuses to acquire any tenant lease, including for forwarded requests: it answers 503 and names no holder. A box validates a holder named for a host in region r against view(r), for its own region and for cross-region callers alike (astra-1.10). The console also verifies identity records, as `internal/console/boxselect.go:147-174` does without a roster.

### 4.4 Box roles

- **The object.** `control/box-roles/<ref>.json` (`{role, by, at}`) holds `serve`, `drain` or `platform`; absent means `serve`. A region default, `control/box-roles/@region-<code>.json`, covers boxes with no object of their own, so a replacement launched during a rollback takes the region's role.
- **Writing and reading.** Only an operator writes it, through `carlos system box role <ref|@region-code> <role>` and its console door, which replace plan 2a's `system_roles.go` and `internal/console/apiboxroles.go`. `ChangeScope` gains `control/box-roles` (`internal/release/changeindex.go:53-76`). A box reads its own and its region's object at start and whenever that scope moves.
- **Publication.** A box publishes its effective role, and `drained: true` once a drain is complete (§13), in new additive edges fields. Readers that do not know the fields treat the box as `serve`.

## 5. Local copies: the release marker

### 5.1 The hazard

`restorePlain` keeps any database file on disk (`internal/activator/backend_exec.go:819-820`). That is safe only while a region has one box (`internal/activator/activator.go:2302-2310`). With N boxes, a box can wake a host from an old copy and serve stale data. Litestream then uploads a different history under transaction ids S3 already holds (`litestream@v0.5.14/replica.go:170-176`, `:208-215`).

Rev 1 compared checksums. Litestream v0.5.14 writes LTX files with no database checksums (astra-1.1), so that proof does not exist, and it is cut.

### 5.2 Writing the marker at release

Today a graceful release deletes `lock.json` (`Replicator.Close`, `internal/lease/lease.go:497-524`, through `ReleaseLease`, `s3/leaser.go:171-200`). On an HA box it instead does the following, in order, after the final database sync and the final files and wake-state publish:
1. **The local record.** Write `<db>.release.json` beside the database, and fsync it. It holds:
   - the marker fields below;
   - the database file's identity: inode, size, `mtime_ns`, `ctime_ns`, and that its `-wal` is absent or empty after the checkpoint;
   - a **files tree digest**: a SHA-256 over every entry of the files directory and the platform files, each as (path, type, mode, size, inode, `mtime_ns`, `ctime_ns`). It reads metadata only, never contents.
2. **The marker.** Overwrite `lock.json` by a conditional PUT, with `If-Match` on the held lease's current ETag. The marker is `{generation, expires_at: 1970-01-01T00:00:00Z, owner: "released/v1;ref=<ref>;iid=<iid>", carlos_release: {v:1, box, iid, lifetime, txid, files_gen, at}}`:
   - `lifetime` is the record's incarnation id (`provision.Incarnation`, as `internal/host/runexec.go:101-106` computes it);
   - `txid` is the replica position after the final sync;
   - `files_gen` is the last manifest published, as a sequence number and hash.

The marker is safe for every existing reader:
- Litestream decodes `lock.json` without refusing unknown fields (`s3/leaser.go:217-220`), and it reads an expired lock as free (`:96`).
- The package's own `LockState` (`internal/lease/lockstate.go:94-98`) and the tombstone code's `leaseFree` (`tombstone.go:68-77`) also read it as free. That is the same trick `LiftTombstone` uses.

So old binaries and non-HA boxes see a marker as a released lease.

**Failures.**
- A 412 means the lease is no longer ours: no marker, and the local copy will be set aside next time.
- **A failed marker PUT is an obligation that outlives the replicator** (astra-2.1). Today `Replicator.Close` returns the release error (`lease.go:497-524`) and the activator logs it and forgets the entry (`activator.go:4401`). The existing owed-release path (#292) belongs to `Held.Release` and retires itself after expiry (`lease.go:341-350`), which would strand an HA lease forever.
  - On HA boxes, `Close` returns the exact marker body and the ETag it was conditioned on.
  - The activator keeps both in a retry queue, persisted beside the local record so an agent restart resumes it. It retries with the same condition and backoff.
  - **Expiry never discharges the obligation.** It ends only on success, or on a 412 (someone else has the lease now).
  - Until then the host stays unacquirable by other boxes, which is safe.
- **What `clean` means** (astra-1.4 r2). The marker is `clean: true` only if the final sync succeeded and the final files publish was complete: no entry skipped or unreadable (`internal/hostfiles/sync.go:126-175`).
  - Otherwise it is written with `clean: false`. Another box may then acquire, nobody keeps a local copy, and writes or files that did not reach S3 are lost.
  - A host whose last marker is not clean is not ready for retirement (§13).
- If S3 is unreachable, no marker is written. The lease stays held until it expires, and then only this box may take it again (§9.4).

### 5.3 Keeping or restoring at wake

The HA acquire (§9.4) reads `lock.json` anyway, so the decision costs no extra request. A box **keeps** its local database and files only if all of these hold:
- the lock is a clean release marker naming this box's reference and instance id;
- its `lifetime` equals the current record's incarnation;
- its `txid` and `files_gen` equal the local record's;
- the database file's identity is unchanged, with no WAL content;
- the files tree digest, recomputed now, is unchanged.

`ctime` cannot be set from userspace, so a write, rename or chmod since the release breaks the proof.

A host not yet migrated (§8.4) follows today's path. **In every other case,** it renames the local database and files directory aside (`<db>.stale`, `<host>.stale/`, newest kept), purges litestream's local state (`PurgeLocalDBArtifacts`, `backend_exec.go:831`), and restores. That covers no marker, another box's marker, an expired lease, a crash, a different lifetime, `clean: false`, and no replica. The database restores as today (`backend_exec.go:853`). The files restore into a new empty directory, which then takes the old one's place. So `hostfiles.Restore`'s preservation of unlisted paths (`internal/hostfiles/restore.go:42-47`) never applies (astra-1.4). On HA boxes the move-staging fallback (`backend_exec.go:833-851`, `:3509-3529`) does not run: staging leftovers never authorize a promotion (§14).

**What this loses, stated plainly.**
- After an agent crash, the box re-takes its own lease when it expires, and only with an emptiness proof (§9.6). It then restores, losing the writes not yet in S3: about a second for the stream class.
- An instance whose box crashed before its first replication starts fresh. Everything it wrote is lost.
- No copy is ever kept because it is "ahead" of S3.

**#199.** An older lifetime's copy can never match, on any box, whether or not that box saw the delete. §11 refuses the S3 half.

### 5.4 Cost

On the warm path: no LIST and no checksum. The acquire costs one GET and one conditional PUT (§9.4), against today's single create PUT. The release costs one PUT, where today's DELETE was free. So each sleep-and-wake cycle on an HA box costs 1 GET and 1 PUT more than today (§18).

Turning HA on for a box writes no markers for leases released earlier. So each of its instances restores once, on its first HA wake.

### 5.5 The loss window (H3, astra-1.5)

The local WAL capture runs every 10 s (`lease.go:96-104`, applied at `:406`). On HA boxes, the stream class (`activator.go:428-431`) captures every second instead: one local WAL check per second per awake instance, CPU only, no S3.

The batched and daily classes keep their 5-minute and 24-hour sync intervals (`activator.go:438-443`). In a failover they lose up to that interval. The console states it beside the class, and the terminate drill measures committed-write loss for each class (§21).

## 6. Who serves

### 6.1 What serving boxes run (astra-1.11)

Pool membership is a tenancy boundary: a box may host only instances in pools it serves. An ingress box outside the host's pool forwards to an eligible peer or refuses the request; it never hosts the instance. The decisions in §6.2 and §6.3 apply within this boundary, including A20's low-headroom fallback and N-HA7's switch-off fallback. Local configuration supplies this membership through `ReconcileConfig.ServedPools()` and `PoolEvidence.Serves`: unconfigured pools mean only the shared pool (`""`), while invalid-only configuration means no pools. Missing or malformed remote pool evidence does not grant membership.

Ingress forwarding survives deletion of the local registry row. The existing record-view refresh publishes routing metadata for valid HA instance records in this region. With the change index off, the existing instance scan supplies the same projection before its pool filter. The projection contains no local path or provisioning authority. A failed refresh retains known names as unavailable; a complete deletion removes them. Existing name, retirement, hold and import decisions still apply before forwarding.

Custom aliases must agree with the primary record's owner, target and lifetime through the existing name resolver. Regional names use the accepted target from the existing alias pass, held in memory and checked against this region's record projection. An ineligible ingress forwards once or refuses; a verified receiver serves only through its own eligible local row. A foreign-region target never causes a lock read in the ingress box's data bucket. This adds no wire field or poll.

A box with role `serve` in an HA region never routes locally:
- a record carrying `Unit` (copied by `RouteFor`, `reconcile.go:478-483`);
- a platform record;
- a non-hibernating socket route.

Those records are not minted there, so a request for one misses locally and is backhauled to the box that publishes it (`internal/edge/edge.go:1611-1645`). Only the platform box runs them. A non-hibernating socket instance has no lease, so a create of one in an HA region is refused, and an existing one blocks that region's readiness (§13).

### 6.2 The invariant and the decision

An awake instance runs only on its lease holder. At box A, for a request to tenant host H:
1. **Healthy, eligible and awake or waking on A:** serve.
2. **A's holder cache names B in view(H's region):** forward to B.
3. **Otherwise A runs the HA acquire (§9.4)**, if A would wake H here (§6.3). If A would not, it runs `LockState`, one GET (`lockstate.go:47-79`).
4. **The outcome:**
   - acquired: wake H on A;
   - free but not for A: forward to the box §6.3 chose;
   - held by an owner in view: forward to it, and cache it;
   - an owner confirmed terminated: take over (§9.4) and wake;
   - anything else: 503, with `Retry-After: 10`, and the suspect alert (§20).

### 6.3 Where a cold wake happens (A8, astra-1.17)

1. **Proven reuse.** The acquire's first step is a GET of `lock.json` (§9.4), so A reads the lock at no extra cost. If it is a clean release marker naming a serving, eligible box B, the wake goes to B: A forwards, or wakes locally if A is B. Only B can keep its copy.

   Eligible means the existing policy: at least 15% of memory and 10% of disk free, and a fresh edges file (`policy.go`).
2. **Otherwise H4.** `boxchoice.ChooseRoomiest` over the cached eligible serving set chooses (`policy.go:77-99`). A wakes H if it is the choice, and otherwise forwards to the choice, which runs its own acquire. `ChooseRoomiest`'s spread input, `running[box].Apps[app]` (`policy.go:83`), comes from per-app awake counts in each box's headroom record (§11), not from the claim's producer (`internal/hostops/loads.go:18`). They are as fresh as the box's last edges publication: 5 to 6 minutes, plus a 30-second fold. Missing or stale counts are read as 0, and the spread stays soft: it never refuses.
3. **If no box is eligible,** an existing instance is still woken, on the roomiest serving box, and the over-capacity alert fires (A20).
4. **Drain and platform ingress always forward** an existing instance to a serving peer, whatever its headroom.

### 6.4 Forwarded requests (astra-1.10)

A forwarded request carries the existing verified hop marker (`edge.go:3097-3131`), and the box that receives it **never forwards it again**. That box is in the host's home region, so it can act on the lease itself:
- H awake there: serve.
- HA acquire succeeds (absent lock, release marker, or its own expired lease): wake.
- Owner confirmed terminated: take over and wake.
- Otherwise: 503, `Retry-After: 1`, and `X-Carlos-Holder: <ref>` when its probe saw a live holder.

The existing no-route refusal (`homemap.go:1359-1362`) is unchanged.

### 6.5 One retry by the first box (A9)

On that 503, the box that first received the request may forward once more, to the named holder, when the holder is in view(H's region) and the request is a GET or HEAD with no body, or an upgrade that has not switched protocols. That is at most two forward attempts, never an onward forward, and so no loop.

### 6.6 The holder cache

Each box keeps an in-memory map from host to holder reference, fed by the owner in a held-lease answer and by `X-Carlos-Holder`. An entry goes when this box takes the lease, when the holder answers "not here", when a dial fails, or when the holder leaves the view. It has a one-hour ceiling and holds at most 50,000 entries. It needs no S3 reads.

### 6.7 Races and lease loss

- **The concurrent cold-wake race.** Both boxes' conditional PUTs target the same ETag (or absence), so one wins and the loser reads the winner and forwards. The winner queues the forwarded request behind its wake (`awaitWake`, `activator.go:1559-1564`).
- **Lease loss.** A failed renewal latches the loss (`internal/lease/health.go:135-147`), and the activator stops the instance at the next request or sweep (`activator.go:1540-1551`, `:4606-4609`).
- **Where it goes in the code.** The work slots into the activator's mesh seam (`activator.go:5479-5483`) and its held-lease branch (`:2275-2280`), and the edge acts on it through `backhaulTo`.

## 7. Duties

### 7.1 Who owns them (A11)

| Instance state | Owner of its duties |
|---|---|
| Awake | Its lease holder. |
| Asleep | The box that released it, or that adopted it (§7.4). Its local registry rows say so, as today. |
| Never woken | Its HRW box in serving(region) (A10). |

A box acts on a duty only after an HA acquire, which every duty needs anyway, since each one wakes or reaches the instance. If the acquire shows the instance held by a live peer, or released by another box, this box drops the duty for that host. That bounds any duplicate an adoption creates to one acquire, at one GET (H7 allows a duplicate tick).

### 7.2 What the duties are

| Work | Today, with N boxes | Under this spec |
|---|---|---|
| **Schedule ticks.** The converger gives every box timer rows (`internal/schedule/converge.go:18-20`). | Every box delivers every tick. | Only the duty owner's runner delivers. A non-owner advances its own row past a tick once the tick is 15 minutes old. A new owner delivers every younger tick it has not advanced. A change of owner can deliver a tick twice (H7). |
| **Due wakes** (`next_due`, `activator.go:4996-5050`) | Only the box that slept the instance knows the time. | The releaser keeps them, as today. A departure moves them by import (§7.4). |
| **App once-timers** (`internal/schedule/control.go:15-19`) | Kept in the waking box's registry only. | They stay in the holder's or releaser's registry. Their earliest deadline goes into `next_due`. The rows travel in the wake state (`hostfiles.ExportWake`/`ImportWake`, `internal/hostfiles/wake.go:47,84`), which is continuous (S1 §5.6). A new owner imports them before it delivers. |
| **Sidecar due wakes**, a native sidecar's only timer source (`activator.go:5032-5044`) | Excluded from edges files (`internal/host/edgesfile.go:481-500`). | In the releaser's registry, as today; the sidecar's wake state carries them, and the scan includes sidecar hosts. |
| **Always-on workers:** the boot pass (`internal/host/agent.go:705-724`) and the sweep (`activator.go:5052-5084`) | Every box tries; the rest retry every sweep. | The holder runs one. With no holder, its HRW box starts it. A box that met a live holder skips it until that holder leaves the view. Termination confirmation cancels the wait at once, with no periodic probing (astra-1.9). |
| **Co-spawn sidecars** (`activator.go:17-25`) | Start on the box that woke the instance. | Unchanged: the holder. |
| **`carlos run`:** the record names one picking box (`runexec.go:109-119`) | Any box may pick. | Only the duty owner picks. |
| **WebSockets** | Held on the waking box. | On the holder. A forwarded upgrade rides the backhaul; the plan confirms it does. |
| **Static sites** and **housekeeper duties** | Every box, and one election. | Static sites are unchanged. Group members never contend for the housekeeper lease. The election runs among fixed boxes. At least one fixed box must contend. The platform box is always fixed (§12.5). Paul's ruling 2026-11-07 (W2b). |

### 7.3 Keys and tokens (astra-1.6)

Every producer of `<host>.env` secrets runs **only on the lease holder, after the restore** of §5.3:
- the launch paths: `prepare.go:83-87`, `backend_exec.go:1034-1039` and `:2130-2137`. They mint an admin token or instance key only when the restored platform files hold none, and only if S3 answers "no such key" for the host's files manifest;
- the schedule runner's token preparation: `runner.go:564-586` through `scheduleToken` (`internal/host/schedule_wiring.go:186-205`) runs `EnsureAdminToken` before delivery on any box, and its fence grants no durable authority (`internal/activator/scheduled_token.go:3-6`). On HA boxes, preparation moves to the delivering holder, after its restore;
- the instance-key backfill (`internal/host/instancekeys.go:14-27`, `:75-85`): disabled on HA boxes, since every launch mints anyway;
- `claim_snapshot.go:120`: deleted with the claims.

`instance.key`, `report.token` and `<host>.env` are continuous on every plan (H6). A newly minted key is published durably, with the manifest PUT acknowledged, before the app starts. A failed publish fails the launch.

### 7.4 The only transfer: scan and import (I3)

No duty files exist, and nothing is published for transfer. The wake state (timer rows, `next_due` and replication) still syncs to S3 at about 1 s (N-HA5), because restores need it. One import function moves duties when a box leaves:
- **`adoptHost(host)`:** read the host's wake state from S3, import it into the local registry (`hostfiles.ImportWake`, `internal/hostfiles/wake.go:84`), and mark the host adopted. From then on this box's sweeper and runner act on it, after the HA acquire as §7.1 says.
- **On a confirmed termination (§9.3)**, the confirming box reads `lock.json` once for every host of the region. It already has the list, because every box adopts every region host record. It calls `adoptHost` for each host whose owner, or whose release marker's releaser, is the dead box.
- **On drain completion (§13),** the draining box has slept every instance with a clean marker. The serving box that is the HRW box over the drained box's reference runs the same scan, for hosts released by the drained box, when it sees `drained: true` on its fold.

**Duplicates and failures.**
- Two boxes may both scan the same departure. Their duplicate imports cost at most one extra acquire per host (§7.1), and H7 allows a duplicate tick.
- A scanner that dies part way leaves the dead box's edges file in place, so the next confirmation repeats the scan. A drain scan repeats on the next fold while `drained: true` is still published.

**What can be lost.** A timer registered in the last second before a crash, before its wake state synced. The edges files' existing due entries for cross-box wake routing stay as they are, but failover does not depend on them.

### 7.5 A pool nobody serves any more (DR-5)

**The fault.** Dev rehearsal N6 (2026-11-08) destroyed the whole UK group. The fixed box dennis serves no named pool. Both members' departures were proven, but g-428c05c1 was the last releaser of both pool `ha` locks. §7.4 finishes a departure only when every host whose lock names the dead box is adopted or superseded. dennis may not adopt a pool `ha` host, and no other box could, so the departure never finished. Its edges file and status snapshot stayed, and the scan paged every retry. Flagship has the same shape: a US group plus the fixed box adi with no HA pool. Any switch-off or aborted bring-up would leave the same residue.

**The rule.** A host whose lock names the departed box is **unserved** when all of these hold, and the scanning box then records it as discharged without importing it:
1. The lock is a release marker naming the departed box, clean or not, or a held lock whose expiry the scanning box has seen pass. The scan already waits for expiry before any adoption (§9.4); it waits the same way here.
2. The scanning box could adopt the host if it served the host's pool: same placement, an HA record with a lifetime, an instance or a sidecar whose placement rule this box meets, and this box is not denied. Every other refusal keeps blocking, as today.
3. No box that could adopt it remains. The scanning box's departure view is complete, and every box in it with the same region, placement, data bucket and secrets key fingerprint either publishes known `served_pools` without the host's pool, or is a group member with a departure enrolled in this box's journal (its termination is proven). Only a group reference can be proven gone: it names one instance forever. A fixed reference is reused by its replacement, which an earlier incarnation's proof says nothing about, so a fixed box that serves or may serve the pool always keeps the departure blocked, including when the departing box is itself fixed (Astra DR-5 R1 P1). A box whose `served_pools` is missing or malformed counts as a possible server, so it keeps the departure blocked.

An unserved discharge holds only while the rule does. One finalization gate, immediately before the conditional edges delete and after every other step of the finalize, rechecks every unserved host against the box's current view and policy; one that no longer qualifies sends the departure back to a fresh walk before anything is deleted (Astra DR-5 R2 and R3 P1, ruling option A by agent manager 8a3d302). The residual window, a server whose edges file the view has not folded yet, is the publication race below: the view lags publication by up to a fold period, so no local check can close it, and its outcome is the accepted one. An unserved host gets no import, and its lock is not touched. The departure then finishes as §9.3 says: edges file, index, status snapshot (DR-2) and queue message. The scan logs one diagnostic per host (`ha_departure_unserved`). It sends no page, because the operator removed the pool's last server.

**Who finalizes.** Every HA box that enrolled the departure, as today; no new role. The departure controller already runs on every HA box, holds the termination proof and does the scan. Finalizing is idempotent: the deletes are conditional, and a box that finds the edges file gone moves on. The deployment housekeeper was considered and rejected. It is one elected fixed box and would add a dependency to every departure for a case the scan rule covers. A fixed-box-only rule was rejected too: a surviving member that does not serve the pool is in the same position as dennis.

**Prerequisite: a fixed box that finishes departures.** The rule runs only on a box whose termination recovery is running. A fixed box needs, in `host.env`: `CARLOS_REGION_HA=1`; `CARLOS_TERMINATION_QUEUE_URL` (the region's terminations queue, same account and region as the box); `CARLOS_DEPLOYMENT_BUCKET`; `CARLOS_HIBERNATE_BUCKET` and `CARLOS_HIBERNATE_REGION` (the region's data bucket, in the box's own AWS region); a parseable `CARLOS_SECRETS_KEY` (its fingerprint is the scope); `CARLOS_REGION` as the members have it (empty in the home region); and `CARLOS_HA_FIXED_BOX_IDENTITIES` naming every other fixed box of the region. Its role needs the region-host grants: receive and delete on the queue, `ec2:DescribeInstances`, read and list under the hibernate prefix, put and get on `control/terminations/`, and delete on `control/edges/*` and `status/boxes/*`. The journal line "Termination recovery is running." confirms it. A fixed box without these (dennis after U1) finishes nothing, and DR-5 cannot help it.

**What this does not change.**
- **Takeover.** No box acquires, renews or rewrites the lease of an unserved host. A later server of the pool acquires it as §9.4 says: a release marker is open to any box, and an expired lock needs the persisted termination proof (N-HA16). "Takeover only after proof and expiry" stands.
- **Serving.** Nothing here makes a box serve a pool it does not serve. Requests for the host keep failing until a box serving its pool exists, as they did the moment the pool's last server left.
- **Duties.** The host's scheduled duties (due wakes, timers, ticks) stay in its wake state in S3 (§7.2). They run again when a box serving the pool wakes the host, which imports the wake state at restore (§5.3). Until then they do not run; nothing could run them. A box that later starts serving the pool does not scan for unserved hosts. That is a follow-up, not part of DR-5.
- **The race.** A new server of the pool that has not yet published its edges file is invisible to rule 3. The departure can then finish without it; the new server still wakes the host on its first request, and the duties wait for that wake.

**Timing.** N6 also took 5 min 44 s to retire g-2d46d1d5, which had nothing to adopt; the target was 5 minutes. Three delays added up:
- each 30-second step scanned one departure, so two departures took turns;
- an inventory round asked for inside the 60-second spacing was dropped rather than deferred, so a departure whose evidence came 30 seconds after another's waited for a later round;
- the full lock rescan after a clean adoption pass waited a further 30 seconds.

DR-5 changes all three. A step scans every due departure (up to 8, within the step's budget); a departure that waits, for inventory or a lease, does not stop the next one. An inventory request inside the spacing is kept and starts when the spacing ends; the spacing and the limit of three rounds per piece of evidence stay. The rescan is due as soon as the adoption pass is saved. The bound is **3 minutes from termination proof to edges file and status snapshot gone, under record churn**, with a production-wired test of the N6 shape (whole group gone, a fixed box with no named pools, churn writes) asserting it and asserting Route 53 steering unchanged.

## 8. Per-instance files (H6)

### 8.1 What is there

App files live in `<instance dir>/<host>/` (`internal/layout/plan.go:196`). The H6 trio is `instance.key`, `report.token` and `<host>.env`, synced with the wake state. `<host>-sidecar.env` and `<host>.config.env` are rendered from the bucket on every box, so they are not synced. Today nothing claim-free publishes files: `hostfiles.Run` has no production caller.

### 8.2 The mechanism

The location is the host's hibernate prefix (`activator.go:138-150`) plus `files/0/`. Objects are immutable and the manifest is replaced by compare-and-swap (S1 §5.6). Only the lease holder writes, and nobody else can acquire while it might still run (§9.4).

- **At wake:** §5.3 keeps the tree or restores it into a clean directory, platform files first, before any key mint or app start.
- **While awake:**
  - continuous plan: `hostfiles.Run` (`internal/hostfiles/run.go:22,44`), with its deadline set to 10 s for app files (N-HA5);
  - snapshot plan: a full publish every `files_snapshot_interval` (15 minutes by default), when a local digest says the tree changed;
  - the H6 trio (`instance.key`, `report.token`, `<host>.env`) and the wake state: a 1 s deadline on every plan (N-HA5).
- **At sleep:** a final publish, then the release (§5.2).

### 8.3 The setting

`files_durability` (`continuous` or `snapshot`, default `snapshot`, H8) and `files_snapshot_interval` become per-app platform settings, read with the app's configuration. An operator door sets them; Carloku maps its plans to them. Console text goes through copy review.

### 8.4 Migration, then backfill (astra-1.15, astra-3.3)

**N-HA7 (rev 6.1):** P1a migrates nothing. A born-HA host's first wake runs under the HA acquire with an empty baseline, refused if its hibernate prefix already holds anything. The migration below belongs to the later, operator-run slice, which replaces its automatic pass with a held, offline step.

**Migration.** Each host is migrated once, before any HA wake of it. Migration publishes the host's baseline: the files manifest, the H6 trio and the wake state; the database is already in S3. A box may publish it only if all three of these hold:
- its local TXID equals the newest TXID in S3 (one LIST of level 0, once per host);
- the lifetime matches: its registry row was minted for the current record and never re-pointed (`reconcile.go:2300-2320` re-points rows; such a row is not migratable);
- it is the only box in the region holding a local copy. Each HA box publishes a one-time inventory, `control/ha-migration/<region>/<ref>.json`, listing the hosts it holds copies of and their TXIDs. A box migrates a host only once every box in view(region) has published its inventory.

**Ambiguous hosts are refused.** A host with more than one copy, or none that matches, is reported in readiness for the operator. It stays out of HA: its wakes follow today's path. Flagship regions have one box each today, so ambiguity can only arise on dev.

**After migration.**
- The migrating box writes the host's first release marker, clean, naming itself. From then on the host is HA-on, and the acquire's GET of `lock.json` tells every box so.
- A host created after activation has no copy anywhere, so its first HA wake migrates an empty baseline.
- Readiness counts migrated hosts.
- Migration refuses a host with a live tombstone or move staging.

**Backfill** obeys §5.3 like every other writer:
- an awake HA-on instance publishes through its live lease handle;
- a sleeping one is published only by a box that holds a proven copy, or after a restore.

`files_published_at` is recorded only on a complete publish, with nothing skipped or unreadable. A skipped, partial or failed publish keeps readiness false.

## 9. Termination, takeover and expiry

### 9.1 How a survivor learns

- **The event.** The EventBridge rule forwards EC2 `terminated` changes to an SQS queue (`infra/modules/region-host/main.tf:835-888`). The box role can receive from and delete on it (`main.tf:890-904`). Each HA box long-polls it with 20-second waits. A message about an instance that is not a box of this deployment is deleted.
- **Suspicion.** A forward to a holder fails to connect within 2 seconds, or a lease names an owner that is not in view.

### 9.2 Confirmation

One `DescribeInstances` for the owner's instance id in this box's AWS region (`internal/termfence/fence.go:154-166`). The box role has the action in the inventory statement (`main.tf:203-235`). The check is `termfence.Verify`'s (`fence.go:177-198`): found, the same instance id, the same account and region as this box's identity document, and state exactly `terminated`.
- Absence is not evidence (`fence.go:86-90`), and `shutting-down` is not terminated.
- An event only prompts a describe.
- A positive answer is cached for 24 hours, a negative one for 10 seconds.

### 9.3 After confirmation

The confirming box:
1. runs the scan and imports (§7.4);
2. only then deletes the dead box's edges file on its ETag, and the queue message. That bumps `control/edges` (`changeindex.go:71`), and every box drops the dead box from its views within about 30 seconds;
3. counts the confirmation (§20), and cancels any duty backoff keyed to that box (§7.2).

### 9.4 The HA acquire, and why expiry is not enough (astra-1.2)

On an HA box, the lease package's acquire reads first: one GET of `lock.json` with its ETag. Then:

| Lock state | Action |
|---|---|
| Absent | Create, with `If-None-Match: *`. |
| A release marker, clean or not | Conditional PUT, with `If-Match`. |
| Held and unexpired | A held answer naming the owner (§6.2). |
| Expired, owner is this box's instance id | Conditional PUT, only with the emptiness proof of §9.6. Otherwise refused. |
| Expired, owner confirmed terminated (§9.2, N-HA9) | Conditional PUT: the takeover. A terminated owner's unexpired lock is held until it expires, because a write the dead process already sent can still land. |
| A lifted tombstone, left by a move before the region went HA | Conditional PUT; never keep the local copy. |
| Anything else | Refused: another box's expired lease, an old-format owner, or a live tombstone. |

The refused cases keep the instance down until its owner is terminated or the owner itself re-takes the lease. **Expiry alone never lets another box acquire.** That holds for a stopped agent whose app processes still run, a frozen process, and a box that has lost S3.

- A 412 on any write means re-read and decide again.
- A successful write starts the renewer as `AcquireTTL` does (`lease.go:206`). The wake continues from step 1.5 (`activator.go:2288-2301`), then §5.3.
- Only a box that would wake the instance under §6.3 takes over.
- Non-HA boxes keep today's `AcquireTTL`, which accepts any expired lock (`lease.go:193-195`).

**Precondition for a region's HA readiness (§13):** no host's lock has an old-format owner. Such a lock would stay refused until an operator terminated its box.

### 9.5 The cost of the rule

**A hung box's** instances wait for the group to replace it: 2 to 5 minutes (§9.8).

**A box that is alive but has lost S3** keeps its instances down until someone terminates it. Its renewals fail, but no other box may take its leases. Its health stays 200 by design, because a shared dependency must never terminate boxes (S2 §6). The suspect-holder alarm (§20) fires after 10 minutes, and the runbook step is to terminate that instance in its group, which H1 counts as death.

Rev 3's automatic replacement (A22 of rev 3) is cut (astra-2.2): a peer's recent success does not prove S3 is up now, and two failing boxes had no atomic way to decide which goes. **A later improvement** may bring it back, with a bounded decision protocol and witnesses for staggered outages.

### 9.6 Same-box recovery after expiry (astra-1.3 r2)

After an agent crash, a box may re-take its own expired lease only once it has proven the old writer gone. Its agent stops the host's units, and proves the host's cgroups empty.
- **No proof, no recovery.** Layouts with no such proof are refused: nested and rootfs instances, `Backing=unit`, and boxes without cgroup delegation. `wakeHostProven` accepts all of those today (`internal/activator/opset.go:437-453`), and startup cleanup is best-effort (`internal/host/agent.go:592-598`).
- **What a refusal does.** It raises the suspect-holder alarm. The runbook step terminates the box, which then makes the takeover path apply.
- **Same-box takeover before expiry** stays a later improvement. Storage fencing is its precondition: until stores refuse writes from an earlier owner, no box may take a lock early, even its own.

### 9.7 Clock skew

Expiry matters for a box re-taking its own lease and for a survivor taking over a terminated box's lock (N-HA9); each decision reads expiry on one clock, the deciding box's own. The margin is still bounded:
- chrony (Amazon Time Sync) is required on every box;
- the safety margin (5 s, `health.go:19`) must exceed twice the maximum offset, so the maximum allowed offset is 2 s;
- each box publishes its chrony offset, and an alarm fires above 1 s (§20).

### 9.8 Timeline

These are estimates; dev measures each one (§21).

| Phase | Box terminated through the API | Box hung, including just after its first service |
|---|---|---|
| The load balancer stops new connections | 20 to 30 s | 20 to 30 s |
| The group terminates the box | not needed | typically 1 to 2 min after it turns unhealthy, at most the 60 s grace after first service |
| EC2 reports `terminated`; the event arrives | 30 s to 2 min | 30 s to 2 min after the group's terminate |
| First request: acquire, describe, takeover, restore | about a second, plus the restore | the same |
| **Total, request-driven instances** | **about 1 to 3 min** | **about 2 to 5 min** |
| Until storage fencing (N-HA9) | takeover also waits for the lease to expire, so the totals above are up to about 15 minutes after the last renewal | the same |
| Always-on workers, ticks, due wakes | one sweep (30 s or less) after confirmation; backoffs cancelled | the same |
| Worst case, event lost | the next request's dial failure confirms at once; with no requests, view ageing (15 min) | the same |

- **A hang just after first service** (astra-1.9 r2). The launch lifecycle hook (§12.1) keeps a booting box out of service until it is healthy, so the group's health-check grace is only 60 s. A box that hangs right after its first service is replaced within the same bound, plus at most that minute.
- **A box that has lost S3** waits for the alarm and the runbook (§9.5).
- **A graceful termination** needs no takeover: the shutdown sleeps every instance and writes markers (`activator.go:5186-5194`).

### 9.9 Planned termination

T1/DR-4 makes a planned shutdown write a release marker when stop proofs,
final durability and marker publication finish within the shutdown budget.
The baseline could stop instance-control and D-Bus in parallel with the edge.
With generations enabled, the required `StopGen` proof then failed and release
was never reached. Separately, release's independent budgets could outlast
the agent's 60 s wait, leaving release abandoned at process exit.

`carlos-edge.service` now has `After=carlos-instance-control.socket
carlos-instance-control.service dbus.service` and `TimeoutStopSec=120`.
The 120 s timeout applies to every box's edge, whether or not it runs HA.
Reverse stop ordering keeps those active dependencies available until the
edge stops. There is no `Wants=` on control: its start probe needs the edge's
cgroup, so the agent socket-activates it after the edge starts. Starting
control first in run `20261108T034728-f08de2` left the box not ready for five
minutes. Control has `After=nftables.service` for startup hairpin recovery.
Instance templates retain `BindsTo=` and `After=carlos-edge.service`, stopping
before the edge; reversing that order would put blocking `systemctl stop`
behind the edge's own stop job.

The agent sets its deadline to receipt of SIGTERM + 90 s, before admission
closure and HTTP drain. Existing shorter waits remain. For the effective
shutdown deadline D, release uses these cutoffs:

| Phase | Cutoff | Existing cap |
|---|---|---|
| Files `Final` | D - 40 s | 2 min |
| Replica `Finish` | D - 10 s | 30 s |
| Marker PUT | D | 10 s |

Each phase gets the smaller of its cap and the time to its cutoff, floored
at 1 s. Outside shutdown the existing caps apply. Contexts are cooperative;
admission closure, publisher/sweeper joins and local release-record work can
overrun D. The 120 s systemd timeout is the process-stop backstop, not a
marker guarantee.

The single-writer rule holds on timeout too: no marker until every host
writer is proven stopped, the publisher is joined, and `Final` and `Finish`
have returned. Bounded completion with a durability error can produce an
unclean marker. A stuck finalizer produces no marker; takeover still needs
lease expiry plus owner termination proof (§9.4 unchanged). A deadline is
never proof that storage writes have stopped.

`TestRootHATerminateRelease` (`internal/host/haterminate_rootrunner_linux_test.go`)
uses the real agent, embedded units, systemd poweroff and EC2
`TerminateInstances`. Lease S3 is a loopback fixture whose writes are mirrored
to real S3 off-box; this is not a real-S3 lease latency measurement.
The ledger records these UTC timelines on 2026-11-08:

- Baseline main, run `20261108T033846-e40376`: no marker; control stopped at
  +4.6 s, before the edge, and the stop RPC failed with broken pipe.
- Fixed `a434b157`, run `20261108T040905-1fa711`, acceptance PASS:
  terminate at 04:11:02.207; generation stop at 04:11:04.770; edge SIGTERM at
  04:11:05.292; clean release logged at 04:11:05.446; edge stopped at
  04:11:05.456; control stopped at 04:11:05.471. The mirrored clean marker
  arrived +3.21 s after `TerminateInstances`.
- Earlier fixed run `20261108T035758-9ef70e` had a clean marker at +3.13 s,
  but was INVALID because the observer lost the journal/unit-stop evidence.

No ASG termination lifecycle hook is used (T1/DR-4 ruling). Revisit it only
if EC2 cuts OS shutdown short; the witness did not show that. Cancellation
and joining of Litestream work remains open as G2 F-A. Control now has
`Restart=on-failure` and `RestartSec=1`: with the edge ordered after control,
a socket-activated start of a dead control queues behind the edge's stop
job and stalls the agent's shutdown proofs. Restarting on failure keeps
control available. If control still cannot run, shutdown cannot prove
termination and writes no marker. That failure remains safe.

On group members, the hairpin drop-in's `ExecStop` runs
`systemctl start carlos-hairpin-reset.service` before the edge receives
SIGTERM. The reset service has `TimeoutStartSec=70`, and this stop command
counts against the edge's `TimeoutStopSec=120`. The witness does not cover
this group-member path. A dev group-member terminate check after release
will close that coverage gap.

## 10. Load balancer health

Keep `internal/lbhealth`, with its six conditions (`internal/lbhealth/lbhealth.go:154-178`), and its endpoint (`internal/edge/lbhealth.go:21-39`). A **serving latch** replaces the claim's `SetHosting` caller (`internal/host/claimwiring.go:102-106`).

- **Set** once all of these hold: `host.env` loaded; the first reconcile pass for the region done; the first edges file published with the box's role; and the termination consumer started.
- **Cleared** first in shutdown (`activator.go:5190`).
- A `drain` box stays healthy until it is removed, because it forwards. The `platform` box is not a target.
- **Boot** is covered by a launch lifecycle hook, not by the health-check grace (A23, astra-1.9 r2):
  - the box completes the hook only when the full health predicate holds: the latch and all six conditions. Only then does the group put it in service and register it, and only then does the box publish role `serve` (§4.3);
  - the hook's timeout is the measured boot time plus a margin, starting at 15 minutes, and abandons a box that never completes it;
  - the health-check grace is 60 s, which covers the target group's first two checks.
- **Not added:** S3 reachability (S2 §6).

## 11. Placement inputs, capacity and create refusals

- **Published by each box:** headroom in its edges file (`internal/host/headroom.go:13-16`), whenever `CARLOS_REGION_HA` is on, with a new additive `apps` map of per-app awake counts for apps it runs (§6.3); its role; and its private address. The private address comes from plan 2a, split out of the claim code (§16.2).
- **The console** reads live edges files and verifies identity records (`boxselect.go:147-174`). It publishes `Carlos/Region EligibleBoxes` (`internal/console/awsregionmetric.go:56-70`) from console start when `CARLOS_REGION_METRICS=cloudwatch`, instead of from `StartClaimRecoveryPass` (`internal/console/hostclaimops.go:44-61`). `regioncapacity.go` counts with the shared policy.
- **The create door,** for an instance, a standalone sidecar, or a first route through domain attach, in an HA region:
  - refuses with 503 and the approved no-capacity message when no serving box is eligible, alerting at most once per region per hour (A20);
  - refuses a non-hibernating socket instance (§6.1);
  - refuses a hostname with any predecessor object under its hibernate prefix: LTX files (the existing rail, `internal/console/createleftovers.go:53-75`), anything under `files/0/` (which holds the platform secrets), or a `lock.json` whose release marker names another lifetime (astra-1.14). The refusal names the leftover.
- **Wakes are never refused for headroom.** Group membership is not an input.

## 12. Infrastructure and boot (S2's plan 2c, claim-free)

### 12.1 Group mode in `infra/modules/region-host`

Today the module makes one `aws_instance` and one `aws_eip` (`main.tf:536-587`). Group mode adds:
- **A launch template,** as S2 §4: the same AMI, type, root volume with delete on termination, security group and profile; IMDSv2 with hop limit 1; an auto-assigned public IPv4 for cross-region dials. The user data names the deployment, bucket, region and AWS region.
- An Auto Scaling group has `min = max = desired = box_count` (H5) across at least two zones, except during one serialized operator-owned maintenance transaction: temporarily lower minimum and desired by one to put that same member in Standby without launching a replacement, keep maximum and total membership fixed, and restore desired then minimum only after the member is ready to return. Health checks are ELB plus EC2, with a 60-second grace. A launch lifecycle hook (`autoscaling:EC2_INSTANCE_LAUNCHING`, default result `ABANDON`) is completed by the box when the full health predicate holds (§10). No instance refresh, and `AZRebalance` is suspended.
- **A Network Load Balancer, with its own security group** (astra-2.6), admitting 80 and 443 from anywhere.
  - One subnet mapping per group zone. Zone A carries the region's existing EIP, as a standalone `aws_eip` with `prevent_destroy`; other zones get new, unpublished EIPs.
  - Cross-zone on; TCP 80 and 443; instance targets, so the client IP is kept.
  - Deregistration delay 30 s. Health checks are HTTP on 80 at `/.carlos/lb-health`, every 10 s, 2 healthy and 2 unhealthy.
- **The target security group** admits:
  - 80 and 443 from the NLB's security group, for both traffic and health checks;
  - 443 from anywhere, as today (`main.tf:97-107`), because cross-region backhaul dials each box's public address on 443 (`internal/edge/edge.go:3056`) from changing addresses. That path is hop-signed;
  - the backhaul port from the VPC CIDR.

  Drills check public traffic from outside the VPC.

  **Later: close 443 to everything but the NLB** (follow-up, 2026-10-28). Port 80 already admits only the NLB. 443 stays open from anywhere only for cross-region backhaul. The plan is for backhaul to dial the far region's NLB address instead of a box's, with the target box forwarding to the holder. §6 alone does not allow that: §6.4 refuses to forward a request that was already forwarded, and §6.5's retry belongs to the original box, so a backhauled POST landing on a box that is not the holder would get a 503. Closing 443 therefore also needs its own design for that second hop. After it, 443 admits only the NLB's security group, and no box address bypasses the NLB's health and drain. Private links between regions (peering or a transit gateway) were rejected for this: the default VPCs all use 172.31.0.0/16 and cannot peer.
- **The termination rule and queue:** unchanged. **Alarms:** §20.

### 12.2 IAM

- **Box role:** SSM reads on `/carlos/<deployment>/<region>/*` and `/shared/*`, with `kms:Decrypt` under the `ViaService` and `PARAMETER_ARN` conditions; the existing SSM Deny; an explicit HA statement for `ec2:DescribeInstances`; and `autoscaling:CompleteLifecycleAction` on its own group's ARN only. No other Auto Scaling, ELB or EC2 write right.
- **Console:** nothing new. **Operator seeding:** `ssm:PutParameter` and the KMS actions (S2 §5 step 2).

### 12.3 Boot

1. **Harden.** This includes the nftables gate that keeps tenants away from IMDS credentials.
2. **Configure.** Fetch the bootstrap binary and check its SHA-256 from SSM. Then `carlos system host-env write` (`internal/hostenv`, plan 2b), minus `CARLOS_HOST_CLAIM*`.
3. **Install.** `carlos bootstrap`, then `carlos system install-channel` (`internal/host/installchannel.go`), as built. Its floor check is a no-op while no moves floor is published.
4. **Start the agent.** No joining mode, enrolment or guard-arm.

A failed step leaves the box never healthy, and the group replaces it.

### 12.4 Hairpin (A21, builder-3)

With client IP preserved, a connection from a box to its own region's NLB address that the NLB routes back to the same box fails. Callers on a box include the console, sidecars, webhooks and tenant code.

So each box installs an nftables output rule that redirects TCP 80 and 443 destined to its region's ingress addresses (the NLB EIPs, from SSM) to its local edge. The tenant nftables gate applies the same redirect to tenant traffic. Client-IP preservation stays on. Dev verifies it from the agent, a tenant process and a sidecar.

### 12.5 The platform box, the cut-over and the provider boundary

- **The platform box** (IE, H24) stays in fixed mode with its own new EIP for the relay and MX. S2 §6's steps apply. It is not a target.
- **The cut-over** costs a few minutes per region (S2 §9 step 3), announced, and measured on dev.
- **The provider boundary.** The core assumes one object store with conditional writes, N hosts running `carlos`, and DNS. The AWS adapters are the termination oracle and event source, box identity (the instance id in the owner), the private address, the group and load balancer (tofu only), the CloudWatch metric and the hairpin addresses. Without a termination oracle another box can never take a dead box's leases, so off AWS an HA region is refused until a provider adapter exists, consistent with H26.

## 13. Retiring the old box (N-HA2)

This is the sequence for UK, US and AU; IE differs in step 5.

**Preconditions** (N-HA7: retiring an old box also needs the operator migration slice, so the old box's existing hosts can become HA):
1. The HA release runs on the old box and the console.
2. `CARLOS_REGION_HA=1` is set on the old box. With one box every rule is a no-op beyond the markers and one restore per instance (§5.4).
3. Readiness, from `carlos system region readiness <region>`, reports:
   - every instance has a replica, a complete `files_published_at` (§8.4), and no unclean last marker (§5.2);
   - no old-format lock (§9.4);
   - no non-hibernating socket instance (§6.1).
4. The group is built, healthy behind zone B's address, and rehearsed there, including the hairpin check.
5. Gate G5 holds (§19): P4 and P5 are designed, shipped and rehearsed, so the region is never left unable to move or import (N-HA4).

**Steps:**
1. **Join.** Register the old box in the target groups as an ordinary member.
2. **Drain.** `carlos system box role <old> drain`. The box stops waking, forwards everything to serving peers whatever their headroom (A20), and sleeps its awake instances one at a time:
   - a graceful stop with a marker, a 5-second pause, then the next;
   - a request for a host mid-stop waits for the stop, then goes to the box §6.3 chooses, which restores it: a few seconds down per app;
   - always-on workers move to their HRW box.

   When nothing is awake, the box publishes `drained: true`, and the scan moves its duties (§7.4).
3. **Cut over.** Disassociate the region's EIP from the old box and add zone A's mapping with it (S2 §9 step 3). A few minutes down, announced.
4. **Stop** (A19, astra-1.13). Deregister the old box, wait 30 seconds, and stop the EC2 instance. It holds no leases, its duties are adopted, and it is not a group member.
5. **IE instead:** set role `platform`, deregister it, keep it running, and swap it to its new EIP, moving the relay and MX in the same window (S2 §6 and §9).
6. **Accept** after seven days, then terminate the stopped box (not in IE).

**Rollback inside the window:**
1. Start the old box.
2. Wait until it is healthy.
3. Remove zone A's mapping, and wait until the EIP shows as unassociated.
4. Associate the EIP with the old box.
5. Set its role to `serve`. If the group is at fault, set the group boxes to `drain`.

Its local copies are older than the markers in S3, so each wake there restores. A few minutes down. Before step 3, rollback is just the role change. After acceptance, recovery is forward only. Dev rehearses this exact sequence.

**Cost.** During the window there is one extra box, stopped after step 4. Each region adds a load balancer (about $20 a month before traffic) and EIPs for its extra zones.

## 14. Offline moves and seed import (N-HA4)

**The ruling and its gate.** N-box offline moves and seed import belong to this series (N-HA4), as plans P4 and P5. Each gets its own design document, reviewed before it is planned. Dev and the first test region may go HA without them. No carloku.com region retires its old box until both have shipped and been rehearsed (gate G5, §19).

**Refusals in force until then.** Each is made up front, before anything stops or is written, and names the region:
- the offline-move door refuses a move whose source or destination region is HA, which includes every mixed HA and non-HA move;
- the seed-import door refuses an HA region;
- on HA boxes, the activator's move-staging fallback does not run (§5.3).

**Requirements P4 and P5 must meet** (from astra-2.3, 2.4, 2.5, 2.7 and 2.8):
1. **Durable identity through promotion.** The pending move and its sealed source identity stay durable through acquisition and renewal until promotion is verified complete. Staging leftovers never authorize a promotion: today's fallback mirrors whatever staging remains and ignores delete errors (`internal/activator/backend_exec.go:3509-3529`, `:3555`). Crash witnesses: before promotion, mid-copy, and mid-cleanup.
2. **A pinned stager.** The stager stays pinned, as today (`internal/host/movesoffline_stage.go:59-80`, `:222-228`). It is replaced only after an acknowledged stop or a confirmed termination (§9.2), never because it left a view. Otherwise the move does not advance.
3. **Seed import replaces the route it replaces.** The import is the replacement of an unprovisioned address route identified by `Replaces` (`internal/provision/seedswap.go:28-53`). Its ownership checks, verification gate and `EnvBefore` provenance (`internal/registry/importjournal.go:45`) are persisted region-wide, durably, before the imported route is exposed. Unsupported legacy layouts are refused up front.
4. **The destination writes its own lock.** A destination-region actor validates the completed staging and writes the destination lock. No new cross-bucket rights: the source keeps its push-only grant under `moves/*` (`infra/modules/region-host/main.tf:236-247`).
5. **Mixed moves.** A move between an HA and a non-HA region either has an explicit transport conversion in each direction, or stays refused. A non-HA source makes an encrypted archive and a timer snapshot (`internal/host/movesoffline_seal.go:716-767`), and a non-HA target needs them (`movesoffline_land.go:812`, `:1071`). A conversion covers keys, platform files, timers, and manifest keys made staging-relative (`internal/hostfiles/manifest.go:26-32`).
6. **Direction, not design.** A clean release marker (§5.2) plus a tombstone over it could let an HA source be sealed from S3 alone, trusting no box-local data. P4 may start from that idea.

## 15. S2 §8's single-box rows, restated

| Row | Status | Answer |
|---|---|---|
| Move door and `selectMoveBoxes` (`internal/console/apiinstancemove.go:687-713`, `boxselect.go:78-140`, `internal/host/movesphase1.go:502-518`) | Inert | Phase 1 runs only with `CARLOS_MOVES_PHASE1`, which is off. Offline moves: §14. |
| Seed import (`internal/console/seedfloor.go:25-29`, `:88-89`) | Refused | Refused in HA regions until P5 (§14). |
| `CheckOneBoxRegion` (`internal/hostfence/onebox.go:12-35`) | Inert | Its callers are claim-only, and claims are off. |
| Warm cache (`activator.go:2302-2311`, `backend_exec.go:819-820`) | Built | §5. |
| Hosts unique to one box (`internal/console/apiinstances.go:523-527`) | Rewrite | Show the box whose snapshot reports the host awake, or none. |
| EIP list (`internal/console/view.go:178-237`, `server.go:1301-1376`) | Rewrite | The region ingress list (`CONSOLE_REGION_INGRESS`, from tofu) plus `PLATFORM_EDGE_IPS`. Copy review. |
| Forwarding dial (`homemap.go:159-174`) | Keep 2a | The address source moves out of the claim code (`internal/host/edgesfile.go:983-988`). A box publishes only addresses IMDS reports (`:733-757`). |
| `consoleBoxLabel` (`cmd/console/main.go:1719-1729`) | Holds | The console runs on the platform box only. |
| Scoped restart, domain attach, economics, fleet listing, retention (`internal/console/apirestartscope.go:133-150`, `internal/console/domainattach.go:472-500`, `internal/console/economicspass.go:308-318`, `internal/status/fleet.go:158`, `internal/host/retention.go:36-37`) | Hold | Every box of a region, the platform box included (A13), holds every tenant route of it. Cross-region limits predate this spec. |
| Platform routes reaching group boxes | Requirement | §6.1 excludes them from serving boxes. The platform box publishes them (`edgesfile.go:478-519`) and group boxes backhaul them. Tests cover it. |
| Flagship tofu and scripts | Rewrite | The group, load balancer and platform box. Group boxes use §12.3. |

## 16. What happens to existing dormant code

### 16.1 Kept

`internal/lbhealth`, `internal/edge/lbhealth.go`, `privateDial` and `dialAddress`, `internal/edgesfile/private.go`, `awsaddr.go`, `boxaddress.go`, `headroom.go`, `internal/boxid`, `boxrecord.go`, `boxreference.go` with `GroupBoxReference`, `internal/boxchoice`, `internal/termfence` (with `Box` cut to `{Ref, Cloud}`), `internal/hostfiles`, `internal/hostenv` (minus the claim keys), `installchannel.go`, the termination rule and queue, and plan 2a's approved no-capacity copy.

### 16.2 Rewritten

The `SetHosting` caller becomes the latch (§10). The address source moves out of `edgesclaims.go`. The role door (§4.4). `nocapacity.go`, `regioncapacity.go` and where the metric starts (§11). `boxselect.go` keeps `liveEdges` and `verifiedRoster`.

### 16.3 P0: removals this series owns (astra-2.9)

The claims cleanup stopped after R0, R1, R2 and T1, and keeps HA 2a/2b (`origin/design-live-moves-ha`, `docs/superpowers/plans/2026-10-25-claims-cleanup.md`, "Change of course"). So this series does not depend on any parked row. P0 removes only what would act under the redefined `CARLOS_REGION_HA`:
1. **Split the box address source** out of `internal/host/edgesclaims.go`, and delete the `hostclaim.Read` that runs with `CARLOS_REGION_HA` alone (`internal/host/edgesfile.go:983-988`), together with its claim filtering of relocatable hosts.
2. **Delete joining mode:** `internal/host/joining.go`, `joinmode.go` and `joinroot.go`; the `carlos system join` verb; and `carlos-system-join.{service,path}`. `system apply` removes the installed units.
3. **Delete the console's enrolment pass:** `internal/console/enrollpass.go`, `awsmembership.go`, `internal/hostactors/awsmembership`, and the region-HA branch of `StartClaimRecoveryPass` (`internal/console/hostclaimops.go:44-61`). The metric start moves to console start (§11).
4. **Rewrite, not delete:** the `SetHosting` caller (`internal/host/claimwiring.go:102-106`) becomes the latch; `nocapacity.go`, `regioncapacity.go`, `apiboxroles.go` and `system_roles.go` lose their claim halves; `termfence.Box` is cut to `{Ref, Cloud}`.
5. **`beginExecutableChange`** (astra-3.6). With `regionHA` set it writes the legacy marker and checks claim participation, even with claims off (`internal/host/systemparticipation.go:47-53`; `internal/hostfloor/participation.go:25`). A retained or unreadable `.hostexec` would then defer platform updates.
   - P0 drops the `regionHA` arm, so an HA box takes the same path as any other.
   - Root-participation protection (`ParticipationRequired`) is kept.
   - The census row is touched, so it needs a card.

`GroupBoxReference` needs no move: `internal/host/boxreference.go:91` already holds it (astra-3.7).

Every other claim package stays inert with claims off, and is left to opportunistic cleanup. P0 keeps the inventory's live helpers (`Incarnation`, the `park` region helpers, the offline door's absence checks, `ClaimUnitControlGroup`). Before deleting a file it moves out every claims-off witness test that file holds (inventory §4). Changes to root verbs and units need a census card and an approval (AGENTS.md).

## 17. Interactions

- **Moves and seed imports:** refused in HA regions until P4 and P5 (§14). The self-serve moves branches (`origin/self-serve-moves-2` to `-4`) are the base for P4.
- **Nearest region and #199** (`origin/design-nearest-region-199`, rev 2): §5.3 closes the local-copy half with the lifetime in the marker. §11 refuses reused names with S3 leftovers in HA regions, including `files/0/` and the lock.
- **Static sites, the edge asset cache and rootfs apps (#366):** unchanged, except that a box materializes a rootfs image on its first wake there.
- **`db pull`, `db query --at` and the cross-region db forward:** unchanged. They read the replica, so any box of the region serves them.
- **Litestream #284** (`origin/litestream-oom-284`): restores get more frequent, so land slice A before small group instances.
- **The change index (#336):** one new scope, `control/box-roles`. Edges deletions ride `control/edges`.
- **The housekeeper election and certificates:** group members never contend. The election runs among fixed boxes. At least one fixed box must contend per deployment. The platform box is always fixed (§12.5). Certificate serving is unchanged (S2 §6). Paul's ruling 2026-11-07 (W2b).

## 18. Request budget (astra-1.16, astra-1.16 r2)

S3 prices: LIST and PUT $0.005 per 1,000; GET $0.0004 per 1,000; DELETE free.

**Mutations of change-index scopes.** A write or delete under a scope (`control/edges`, `control/box-roles`) is followed by the index's read-modify-CAS: 1 GET and 1 PUT, with up to 4 retries of both on conflict (`internal/release/changeindex.go:108-150`). Every write below that touches such a scope counts that cost. Lease objects are not a scope, so they pay none.

**Steady state, per box per hour.**
- **S3:** unchanged, at about 3,300 to 3,500 today, including the edges timed pass and its index bump.
- **SQS:** 180 long-poll receives, about $0.05 a month. **EC2:** describes only on suspicion, at most one per instance per 10 seconds.
- **The lease TTL** is unchanged (N-HA3).

**Reader amplification.** Each `control/edges` mutation makes every box in the deployment re-read at its next 30-second poll: one LIST per 1,000 keys plus one GET per edges file (`homemap.go:456-491`). Readers coalesce, so the bound is 120 × (1 + B) requests per box per hour for B boxes. The timed passes reach it today; this spec adds only rare mutations (role changes, a dead box's deletion).

**Per event.**

| Event | S3 requests |
|---|---|
| Wake, HA box, local copy kept | 1 GET + 1 PUT (acquire) |
| Wake, HA box, restore | 1 GET + 1 PUT, plus the restore: up to 5 LISTs, plus 1 LIST per extra 1,000 L0 files, plus GETs, plus 1 manifest GET and its objects |
| Wake forwarded for reuse or placement (§6.3) | + 1 GET on the receiving box |
| Wake, non-HA box (today) | 1 PUT; an expired lock costs 2 PUTs + 1 GET (`lease.go:193-195`, `s3/leaser.go:114`) |
| Sleep, HA box | as today, + files publish if changed, + 1 PUT (marker) in place of a free DELETE |
| A failed marker PUT | 1 PUT per retry, with backoff, until success or a 412 |
| Probe of a held lease | 1 GET |
| Takeover | 1 GET + 1 PUT + 1 describe |
| Termination or drain scan | 1 GET per host of the region (500 hosts: $0.0002), + 1 to 2 GETs of wake state per adopted host; on termination, + 1 edges DELETE + index (1 GET + 1 PUT, up to 4 retries) |
| Migration (once per host) | 1 LIST (L0) + the baseline publish; 1 PUT per box for its inventory |
| Role change (console) | 1 PUT + index (1 GET + 1 PUT, up to 4 retries) |
| Awake hour, snapshot plan | at most 4 publishes, none when unchanged |
| Awake hour, continuous plan | up to 720 PUTs per app file being rewritten (2 per 10 s), about $2.60 a month per such file. The H6 trio: up to 2 PUTs a second while written, which is rare |

**Example.** 10,000 sleep-and-wake cycles a day on HA boxes add 10,000 GETs and 10,000 PUTs: about $0.054 a day.

## 19. Switches and rollout

**Switches.** N-HA7: a host is HA when its record carries `ha: true`, stamped by the console's create door for regions in `CONSOLE_HA_REGIONS`; every box honours it, whatever its own switch. On the box, `CARLOS_REGION_HA` gates P1b only. Only the owner format is unconditional. On the console: `CONSOLE_HA_REGIONS` (new), `CARLOS_REGION_METRICS` (exists), `CONSOLE_REGION_INGRESS` (new), and the role, readiness and refusal doors. Per app: `files_durability` and `files_snapshot_interval`.

**Plans.**

| Plan | Scope |
|---|---|
| P0 | The removals this series owns (§16.3); rides in P1a. |
| P1a | **First slice** (N-HA7). Born-HA hosts only: the record flag and `CONSOLE_HA_REGIONS`; owner format, HA acquire, release marker, keep rule, retry queue (§5); the first-wake leftover refusal and empty baseline; files and wake-state publication and the H6 trio (§8); key producers (§7.3); same-box proof (§9.6); the move and import refusals for HA hosts (§14). No migration. |
| P1b-1 | **Slice of P1b** (N-HA8). Takeover on confirmed termination, request-driven: the acquire table takes a terminated owner's expired lock (§9.4, N-HA9). No termination queue consumer, no scan, no duties. |
| P1b | Forwarding (§6), duties and the scan (§7), takeover and same-box proof (§9), admission, latch and lifecycle hook (§10, §4.3), hairpin (§12.4), roles. |
| P2 | Console: role and readiness doors, capacity metric, create refusals (§11), the HA move and import refusals (§14), ingress list, the S2 §8 rewrites (§15). |
| P3 | Infrastructure and boot (§12): group mode, NLB security group, lifecycle hook, boot script, IAM, alarms. |
| P4 | **Design, then plan:** N-box offline moves, meeting §14's requirements, with the self-serve moves owner. |
| P5 | **Design, then plan:** seed import into N-box regions, meeting §14's requirements, with the seeded-instances owner. |
| P6 | Retirement (§13): runbook, drills, rollback rehearsal. |

**First slice and switch-on dates (stopping rules 4 to 6; N-HA7).** The first merge is something Paul can see: P1a, with P0 riding in it, released on dev's boxes, then `CONSOLE_HA_REGIONS` set for dev IE on the dev console.
- **Born HA only.** Hosts created in dev IE after that get `ha: true` and run under the HA rules from their first wake. Each wake logs `kept local` or `restored` with the reason, and the dev wake check shows it. Existing hosts behave exactly as today.
- **Moves and imports.** The console refuses a move of an HA host and an import into an HA-active region before `OfflineStart`.
- **Switch-on dates.** No plan merges dormant without a date: P1b and P2 switch on at G1, P3 at G2, the operator migration slice before G5, and P6 at G5.
- **Unmerged work.** P4 and P5 are written only after P1 merges (rule 4). #199 is handled by this spec's own refusal (§11, and P1a's first-wake leftover refusal), not by the nearest-region design.

**Gates.** Each release rolls dev boxes, dev console, check, flagship boxes, flagship console. P0 lands in P1a.

| Gate | Allows | Needs |
|---|---|---|
| G1 | All of P1b on dev's two IE boxes (`platform-infrastructure/dev/region-ie-b.tf`), as the first N=2 test | P1a released, `CONSOLE_HA_REGIONS` set for dev IE, born-HA hosts drilled; P1b and P2 released |
| G2 | A dev group region (P3) | G1; I4's drills pass within §9.8's bound: terminate, hang, hang after first service through direct backhaul, S3 loss (§21) |
| G3 | The first test region goes HA: the switch on its old box, then its group joins | G2; readiness green; moves and imports refused (N-HA4) |
| G4 | Other carloku.com regions go HA, one at a time: UK, US, AU, then IE | G3 accepted for seven days |
| G5 | Any carloku.com region retires its old box (§13) | P4 and P5 each designed, reviewed, shipped and rehearsed on dev's N-box region (N-HA4); P6 rehearsed on dev |

**Finish line and end goal (Paul, 2026-11-01).** The current finish line is G3: P1b-3, P2 and P3 built, drilled on dev (G1, G2), then the first carloku.com region goes HA. The end goal is G5: adding a bigger box to a region and draining the old one is routine, and each app sees a few seconds of held requests (§13 step 2), not an outage. A box swap, a resize, a box failure and region growth all become that one operation. Once G3 is reached, work carries on to G5. It needs, beyond this spec's plans:
- the operator migration slice (N-HA7), so hosts that were not born HA can join;
- P4 and P5 (N-box offline moves and seed import), designed with their owners;
- P6, the retirement runbook, rehearsed on dev;
- storage fencing, its own design (N-HA9). It is the precondition for any takeover faster than the dead holder's lease, after a crash as well as on a planned swap, so it is part of the end goal and is designed alongside P4 and P5.

A self-hosted deployment gets the same only once it runs a current release on the nested layout.

## 20. Observability and alerts

- **Infrastructure:** the load balancer's `UnHealthyHostCount > 0` for 10 minutes and `HealthyHostCount < box_count` for 25 minutes; `EligibleBoxes < box_count` for 25 minutes, missing as breaching; `GroupInServiceInstances < desired`; abandoned lifecycle hooks; the termination queue's oldest message over 10 minutes.
- **Takeovers and transfers:** a metric and a log line each, with the host, the dead box, the instance id and the latency.
- **Suspect holders:** any host refused for over 10 minutes for a lease whose owner is not confirmed dead, including a refused same-box recovery (§9.6). The runbook says terminate that box in its group (§9.5).
- **Marker obligations** older than 10 minutes (§5.2), and hosts refused by migration (§8.4).
- **Local copies set aside,** by reason: no marker, another box, a different lifetime, an identity change, a digest change, or `clean: false`.
- **Files:** the oldest unpublished change over 5 minutes, or over two intervals on the snapshot plan; failed or partial backfills.
- **Box health:** a chrony offset over 1 s on any box; a wake with no eligible box, at most once per region per hour; the memory alarm, on the group dimension.

## 21. Tests

### 21.1 The simulation

A seeded, invariant-based simulation, `internal/sim/regionha`, test only.

**It models** 2 to 5 boxes, each with local DB and files state and a release record; one S3 with conditional writes, per-host replica chains, `lock.json` with markers, and wake state; EC2's state machine, the group's reaction, its lifecycle hook and its grace period; and a lossy termination queue.

**Actions:** requests, sleeps, kills, hangs, a hang just after the first healthy service reached by direct backhaul, a box dying before a new timer's wake state syncs, migrations with one, two or no copies, one box losing S3, failed and delayed marker PUTs, agent crashes with and without surviving processes, concurrent cold wakes, drains, membership changes, recreated hostnames, and clock offsets up to the bound.

**Invariants** (§3.1 maps I1 to I4 onto these):
- **I1, single writer.** Every replica or manifest write came from the lease holder of the moment, and no two writes for one host share a transaction id.
- **I2, no stale serving.** A box serves a host only from S3's state, or from a copy whose clean marker proved it unchanged since this box released it.
- **I3, no wrong acquisition.** No box acquires another box's lease without a release marker or a confirmed termination, and no box re-takes its own without the emptiness proof.
- **I4, bounded forwarding.** At most two forward attempts, no onward forward, no cycle.
- **I5, liveness.** After a termination, every host can be served within the modelled bound; a failed marker PUT followed by restored S3 lets another box acquire.
- **I6, duties.** Every tick and due wake whose wake state reached S3 is delivered at least once while some serving box exists, including when a scanner dies part way.
- **I7, one key.** No host's instance key is minted twice.
- **I8, lifetimes.** No copy is reused across lifetimes.

**Mutation checks.** Each of these must make the sweep fail:
- keep a copy without the marker, or with a marker written after an incomplete publish;
- let expiry authorize another box;
- re-take the box's own lease without the proof;
- accept `shutting-down`;
- delete the edges file before the scan finishes;
- match only owners, not releasers, in the scan;
- drop a marker obligation on expiry;
- mint before the restore;
- let a forwarded request be forwarded again;
- skip the scan;
- migrate a host held by two boxes;
- let a box serve a tenant before admission.

One 3,000-seed sweep per revision, run serially at nice 19.

### 21.2 Other tests

- **Unit tests:** litestream's decoder accepts the marker's JSON, and `LockState` and `leaseFree` read it as expired. Also every keep and restore reason (§5.3), the acquire table (§9.4), termination verification, `adoptHost`, HRW, the latch, and the hairpin rule.
- **Witnesses:**
  - a failed marker PUT, then restored S3, then acquisition by another box (astra-2.1);
  - a box dying before a new timer's wake state syncs: only that timer is lost, bounded by the 1 s sync;
  - a terminated box's held and released hosts all adopted by the scan, including when the scanner dies part way;
  - a booting box refusing a forwarded request, and a hang just after first service reached by direct backhaul (astra-3.2);
  - migration refused for two copies, for none matching, and for a re-pointed row (astra-3.3);
  - the move capability withdrawn, and the console refusing before `OfflineStart` (astra-3.4);
  - a refused same-box recovery for each unproven layout, and a partial publish leaving the marker unclean;
  - the HA refusals for moves, mixed moves and imports, each made before anything stops.
- **Against MinIO:** the HA acquire, the marker PUT and its retry, and the takeover.
- **Dev drills, each timed:**
  - terminate a box, measuring committed-write loss per replication class;
  - hang one (`SIGSTOP` the agent, or black-hole its health port), including just after its first healthy service;
  - black-hole S3 for one box (alarm, then the runbook terminate);
  - concurrent cold wakes;
  - drain, stop, rollback restart, and the EIP cut-over;
  - public traffic from outside the VPC through the NLB's security group, and cross-region backhaul;
  - the hairpin, from the agent, a tenant and a sidecar.

## 22. Open questions for Paul

None.

## 23. Addendum B10: born HA only in a named HA pool (2026-11-05)

**Ruling.** Paul, 2026-11-05 ~18:00Z (G3-B10, via agent manager 8a3d302): in a region whose HA is scoped to named pools, only creates placed in one of those pools are born HA. Every other create in that region stays legacy on the old box and works exactly as it does in a non-HA region. Customers join the pool later, by choice; nobody is placed without consent. Born-HA creation works in a non-home region.

**What it replaces.**
- N-HA7's stamp rule, for scoped regions only: `CONSOLE_HA_REGIONS` alone no longer stamps every plain instance create there. Unscoped regions (dev IE today) keep N-HA7's rule unchanged.
- P2a's F5 cut (plan `2026-11-01-region-ha-p2-console.md`, Rulings and P2-4/C3: "non-home and pool HA data creates stay refused for G3, 409"), for scoped regions only. Unscoped regions keep F5.

**The switch.** A region's entry in `CONSOLE_HA_CAPACITY_CONFIG` may carry `"ha_pools": ["<pool>", ...]`: a non-empty list of distinct named pools (not the shared pool). A region with the key is **scoped**; a region without it is **unscoped**. The console parses the document once at start for this. An invalid or missing document is not "unscoped": while `CONSOLE_HA_REGIONS` is set, every create that would be HA data under either reading (an unscoped region's rule or a pool create) answers the existing capacity-unknown 503 (`Retry-After: 60`) before F5 or any proof, after the door's duplicate and read-error answers. Plain creates in that state follow today's unscoped rule.

**The rule, per create door (instance, standalone sidecar, domain-attach first route).** Let `haCreate(region, pool)` be: the region is in `CONSOLE_HA_REGIONS`, and either it is unscoped or `pool` is in its `ha_pools`. Every create-path HA gate asks `haCreate` instead of `haRegion`: the stamp, the binary-socket shape refusal (F1), the HA capacity decision, the HA duplicate read, the placement-check ordering, the app-derived region's eligibility, and the standalone sidecar's HA flag. A create with `haCreate` false is a legacy create, gate for gate.

**The proof in a scoped region (§11's leftover refusal).** A born-HA data create in a scoped region, home or not, proves the host's prefixes empty in **the data bucket the config names for that region** (`data_bucket`, `data_bucket_region`), not in the console's own data bucket, so the proof looks where the region's boxes write:
- one bounded LIST (max one key) of `<hibernate prefix>/<host>/` and one of `moves/<host>/`, in that bucket. Any object refuses the create (409, names the class). No store for the region, a store without bounded listing, or a failed LIST refuses with 503 before any write;
- the hibernate prefix is the console's own, from its activator configuration. If that configuration did not load (no `HibernateBucket`), the prefix is unknown and the create answers 503 before any LIST;
- the console's role needs `s3:ListBucket` on that bucket for prefixes `instances/*` and `moves/*` (G3 card item 3; for a scoped home region, the existing grant on its own bucket). This build adds no IAM.

**Invariant I-B10: the proof and every box that could run the record share one storage location.** The configured bucket is where the console looks; reconcile admits a record on any box of its region and pool. So a scoped HA create is refused (503, `Retry-After: 60`) while any well-formed edges file placed in that region, **whatever its age**, reports a valid `data_bucket` or `data_bucket_region` other than the config's (Astra round 3: a box whose publication has stopped may still reconcile and wake records). The block clears only when that file is rewritten matching, or deleted when the box retires. The refusal names the region by its label and the mismatched box, so an operator can find it. The check lives in one place (the capacity observation, consulted by the create door's capacity step). Plain creates and unscoped regions are untouched (agent manager 8a3d302 for Paul, 2026-11-05). Boxes do not report their hibernate prefix, so the prefix half of I-B10 is an operator precondition: the region's boxes use the console's hibernate prefix, and the G3 card checks it on the US box and in the group config. As in P2a, the proof reserves nothing and first wake still proves an empty prefix. Unscoped regions keep P2a's home proof and F5 unchanged.

**Unchanged (N-HA4).** Offline moves, seed import and placement changes into or out of an HA region stay refused region-wide, scoped or not, for legacy hosts as well as HA ones. Seed `--from` keeps its existing rules (`seedPlacementRefusal`, never stamped), as on main.

**Dev.** Dev's IE entry carries no `ha_pools`, so dev behaves exactly as today: plain home creates are born HA, pooled and non-home HA data creates get F5, and existing records (hapair-a1) keep their immutable flag.

**Review budget.** One Astra review of this addendum with its plan, at most three rounds (stopping rules). Round 1 (A1-A5, NOT READY) is answered in this text: the scoped proof always uses the configured bucket (A2), needs the activator prefix (A1), `--from` is unchanged (A3), and an invalid config is a 503 (A4). Round 2 (A6, A7) adds I-B10's storage gate and the Retry-After header on the proof's 503s.

## 24. Readers of edges files

Every platform box writes `control/edges/<ref>.json` through
`internal/host/edgesfile.go`. Readers must distinguish routing evidence
from evidence that a box is a stable DNS target or can run a particular
record. The G3 audit found readers treating members as steering targets,
permanent hostname-history targets, DNS addresses and size limits for
unrelated pools. Housekeeper candidacy had the same membership fault,
though its inputs are local configuration rather than edges files.

### 24.1 What a member's file is

A group member may publish hosts, including platform hosts, or no hosts.
Aliases and wildcards appear only when it serves them. Its `eip` is an
auto-assigned public address used for box traffic, not a stable ingress
address. Replacement releases that address. After termination the file
stays unchanged until the departure removes it (§9.3). Liveness comes from
status reports, bounded generation age where required, and failed dials.

The `g-` name shape does not prove membership. A fixed label may have that
shape. The capacity observation verifies the signed identity and binds the
reference to its account and instance, rejecting conflicting files. Readers
that need membership reuse that proof. Pool evidence answers a different
question: whether a box can run a record in a given pool.

A member must publish `serves_shared_pool:false`. The group boot constructor
(`hostenv.AssembleGroup`) requires named pools and refuses an empty pool or
`@shared`; the writer derives eligibility from the same reconcile
configuration. A console region being unscoped under §23 does not change
this box-side boot rule. The writer guard test runs the boot constructor,
eligibility parser and actual publication pass together.

Steering currently has no cached identity evidence in its pass. Proving
membership there would need additional identity reads. It therefore relies
on the publication rule above and excludes files that say
`serves_shared_pool:false`. Supporting shared-pool group boot would require
changing steering to exclude proven members or use stable ingress before
relaxing that rule. It must never infer membership from the name alone.

### 24.2 The readers

The IDs match the G3 edges-reader audit. A member-aware reader uses pool or
identity evidence to treat members differently. A member-blind reader has
the same rule for every box.

| ID | Reader | Rule and stale-file behavior |
|---|---|---|
| E1 | Edge home map poll (`internal/edge/homemap.go`) | Blind mirror, including last-good files after failed reads. |
| E2 | Name fold, routing and backhaul | Blind: member hosts are real routes. A dead holder fails its dial; retries and the holder cache select alternatives until departure removes the file. |
| E3 | Wildcard parents, served names and certificate warming | Blind: derive names from the published hosts. Names may linger until retirement. |
| E4 | View and holder checks (`holderview.go`) | Blind: members are serving peers (§4.3); generation freshness bounds stale evidence. |
| E5 | Cold-wake and duty placement (`wakeplacement.go`) | Aware through pool evidence and fresh headroom. Only a box serving the route's pool may wake it. |
| E6 | Probe-burst notices | Blind: notify published non-wildcard hosts. Failed dials have a bounded queue. |
| E7 | Certificate settle peer check | Blind: a member is a peer. |
| E8 | Group reader inventory and names-2 latch | Aware through name shape only in the restrictive direction: a false positive raises the release floor. A stale file counts until retired. |
| E9 | Departure observations | Aware through identity, termination proof, exact key and ETag. Delete only after the required scan (§9.3). |
| H1 | Steering (`internal/steering`) | Aware through shared-pool exclusion, with one target per AWS region. Depends on §24.1's publication rule, including for stale files. |
| H2 | Host alias pass (`DeploymentRoutesComplete`) | Blind: live member routes reserve names. Stale status removes them from this fold. |
| H3 | Agent and edge “pointing at us” (`EdgeIPs`) | Blind: member addresses widen accepted destinations while status is fresh. This is not DNS advice. |
| H4 | Move targets, fleet report and T8 | Blind: members make the one-box check refuse. HA regions refuse moves (N-HA4). |
| H5 | Relocation chooser | Aware through shared-pool eligibility and freshness. Named-pool members are excluded. |
| H6 | Enrollment reference reuse | Blind: any file reserves its reference, regardless of liveness. |
| C1 | Console capacity observation and EligibleBoxes metric | Aware through identity, pool and status. Stale boxes are excluded from capacity but remain evidence for the storage gate (§23). |
| C2 | Hostname history and hosts-used activation roster | Aware through the observation's membership proof. A proven member's disposable disk is not a permanent history target. |
| C3 | Automatic region eligibility | Aware through `serves_shared_pool`: members neither admit nor veto a shared-pool region; stale boxes are skipped. |
| C4 | Explicit-region gate and move placements | Must become pool-aware in §13's plan. Today it ignores `serves_shared_pool:false`; a region containing only members can wrongly admit a shared-pool create. A fixed shared-pool box currently masks this defect. |
| C5 | Instance list “served by” | Blind display: lists member hosts, including dead members until retirement. |
| C6 | Claims executor chooser | Aware through shared-pool eligibility and freshness, as H5. |
| C7 | Move selection and release floor | Blind: every file must meet the floor, including stale members. HA regions refuse moves. |
| C8 | Offline moves | Aware through shared-pool exclusion. HA regions also refuse moves. |
| C9 | Seeds readiness and demo claims | Seeds count every box toward the release floor and one-box rule; stale boxes leave readiness unconfirmed. Demo claims use shared-pool boxes. HA regions refuse imports. |
| C10 | Database read forwarding | Blind: requires the published capability, whoever serves it. |
| C11 | Instance size door (`policysize.go`) | Aware through `served_pools`. Fresh boxes count when region and pool match a record, or they publish its host. A stale host claim never counts. With no records, use the app manifest's pool across regions. Unknown or malformed pool evidence retains inclusion. |
| C12 | Lifetimes cutover and watch | Blind: every file needs the release floor and fresh status. A stale member blocks until retired. |
| C13 | GeoIP readiness | Members with edges files serve traffic and need GeoIP. Ignore a retained status row only with verified group identity and an absent edges file; unavailable proof retains the existing readiness checks. The remedy text suggesting manual deletion is deferred; member files require the departure protocol. |
| C14 | Egress grants and fleet-address report | Blind: all published addresses conservatively refuse an allow, including stale files. |
| C15 | DNS guidance, domain placements and purchased-zone apex | Aware: suppress addresses from files publishing `serves_shared_pool:false` in HA regions or bound to proven members by the capacity observation. Reuse the proof without new identity reads. Configured ingress still replaces box-derived DNS addresses. Status freshness excludes dead boxes; a complete empty refresh clears cached addresses. |
| C16 | Console and CLI region names | Blind: any member can name its AWS region. |
| C17 | Asset status home election | Blind, with the same member routing rules as E2. |
| C18 | Domain attach conflict check | Blind: live member routes reserve names, as H2. |
| Scripts | Group roll and boot witness | Aware operator tools: inspect members by reference and check that a completed witness left no member files. |

For C11, actual fresh host publication keeps a box in the size check even
when its declared pool excludes the record. Missing or unreadable record
sets retain the all-box check. An unreadable app manifest cannot narrow the
set. Fleet roster handling is unchanged.

For C15, proof unavailable means there is no identity-based exclusion;
explicit shared-pool exclusion still applies in HA regions. An unproven `g-` label alone
never removes a fixed address. The configured public ingress and explicit
edge-address lists remain operator-owned stable address inputs.

The alert engine heartbeat pass, GeoIP readiness and layout downgrade/migrate guards ignore a platform status row only when its signed identity binds its reference to a group member and its edges file is absent; fixed boxes, fleet rows and unavailable proof retain the existing checks.

### 24.3 The rule for a new reader

A new reader states in its doc comment and this table whether it is
member-aware or member-blind, and why. It must not assume that an edges file
carries hosts, aliases or wildcards, that its box is a steering target or a
stable ingress address, that its box contends for the housekeeper lease,
or that it serves the shared pool. It must not use the `g-` name shape to
grant authority or to exclude a fixed box from DNS.

The reader states what happens to a terminated member's unchanged file.
Its tests include member and stale-member files beside fixed boxes, through
the production constructor and handler or pass. Pool-specific readers also
exercise unknown evidence so old writers retain their behavior. DNS
readers exercise missing configured ingress; configuration alone must not
be the protection against publishing disposable member addresses.
