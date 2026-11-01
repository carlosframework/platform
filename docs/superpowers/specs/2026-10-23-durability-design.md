# Durability: every byte off the box, every box rebuildable

Status: rev 4.3, 2026-11-01: copier readiness and fail-closed box key changes recorded; ready for plans.
Astra round 1 was
NOT READY (6 P1, 7 P2, `CODEX-FINDINGS-durability-R1.md`), and round 2 was
NOT READY (P1-2, P1-6, P1-14; P2-9, P2-10, P2-15;
`CODEX-FINDINGS-durability-R2.md`). Astra R3 final: NOT READY on one P1,
refused up front as Astra advised; P2s fixed; no round 4 (three-round
limit) (`CODEX-FINDINGS-durability-R3.md`; all three in
`docs/superpowers/reviews/`). §12 to §14 map every finding to its answer.
Paul ruled on every open question on 2026-10-30 (R2 to R8, §11).

**Stopping rule 2.** Four families (P1-2, P1-6, P2-9, P2-10) drew findings
in two rounds running. Paul chose **"refuse, and check at restore"**. So
rev 4 stops tracking what it cannot keep exact while copying, and checks
completeness where it is used: a recovery create is held at one gate until
its state is installed and verified; restore chooses only object versions
whose whole set verifies; the drill never claims "current"; and file
publication refuses every platform-named path by one classification. Round
3 is the last.

**Rev 4.3 (2026-11-01).** Paul's 2026-10-31 ruling: the off-account
copier refuses every object a files manifest version names through a raw
secret item (`pubclass.IsRawSecretItem`), with its own test over the
predicate's table; until the operator migration has run, every historical
raw object is refused (§5.5; §6 step 7).

Controller ruling, 2026-11-01: a box whose secrets key changes outside the
console fails closed for escrows sealed to the old key and never reseals
them under the new key. The operator puts the old key back and removes any
trio conflict marker the box left at `<data>/.escrow/<host>.conflict`.
`TestABoxThatChangesKeyFailsClosed` pins this behaviour.

Hostname reuse is #199's: a recreated hostname can inherit its predecessor's
escrow (same app and key) or refuse after a key change, as #199's database
inheritance does today.

Operator recovery: remove `<hibernate prefix>/<host>/files/0/manifest.json`
in the region's data bucket, after which the next wake mints fresh secrets.

**What rev 4 changes**
- A recovery create carries one durable hold, the seed state
  `recovering`, honoured at the one gate every launch and mint passes: the
  registry row (§8).
- The copier tracks no dependencies. Restore and `--at` choose the newest
  version whose transitive set verifies, using the code that verifies it
  today, and fall back and report otherwise (§5.5).
- One classification in `internal/layout` decides what file publication may
  carry; generated config, sidecar environments and the raw trio never go
  raw, with a guard test (§5.3).
- The drill reports restore integrity, replica age and proven staleness
  only (§5.2). It writes its verdict to its own status bucket (§5.2).
- Group-box registries are rebuildable and not replicated (§5.1).


Rev 1 (2026-10-23) was written from a live audit of carloku.com on 2026-10-22
and 23. Rev 2 brought it current: main at 65fd8060 (merged into this branch
at 037714d2), releases through v0.32.0 (on all four flagship boxes), and
every live fact re-read on 2026-10-30, read only (profile `keymail`, account
271376211898). Platform-wide: carloku.com is the first deployment it lands
on. Another self-hosted deployment has the same gaps and is handling them on
its own side.

Discussions on carlos/platform: #352 (escrow), #353 (replication coverage),
#354 (offsite), #355 (files), #356 (store versioning), #290 (replica
freshness), #251 (cross-region failover).

**What rev 3 changed** (kept for the record): refusals gathered in §3.1;
`restore-box` fenced, with a new reference, never for group boxes; lost-region
hosts return as new hosts; born-HA hosts single-database, others with
inventories and whole-set restore; a complete file inventory with large
files uncovered; discovery within the RPO; host-env modes; fleet registry
restore; scheduled proof of the archive and the copy; copy receipts; Q5
corrected; §6 reordered. Rev 4 replaces rev 3's copy-time dependency
tracking and its WAL-index freshness check.

**What rev 2 changed** (kept for the record): §4 rewritten as of
2026-10-30; question 1 became ruling R1; files and escrow reuse region HA's
publication; the sealing rule in §5.4; region HA and the fleet secrets key
folded in; §8 "Region loss" and §9 "Request budget"; claims-based reasons
dropped; tenant names replaced by the shape of each case.

## 1. Why

Paul asked three questions on 2026-10-22. Which keys aren't backed up or in
1Password? Which databases aren't on Litestream? If we lost every Carloku
box, could we recover? The audit's answer was "tenants mostly yes, the
console no". The console database, which holds every account, had no copy
anywhere. Several other things lived only on a box.

On 2026-10-30 he asked how far the platform is from surviving a whole region
dying. The answer is far: cross-region failover (#251) is unstarted. The
nearest useful step is this design. If every byte lives off the box and
every box can be rebuilt, losing Ireland (eu-west-1, the box `annie`, which
runs the console for every account) becomes a runbook and not an outage.
Paul agreed, and asked for this spec to be brought current for review.

Paul's terms, 2026-10-23:

- "If the Irish box disappeared, there's nothing hypercritical on it, but
  anything more than a few hours worth of data would be a massive pain."
- "Low hanging fruit first, and by end of session, everything should have
  resilience and durability built in."
- Standing rule: carloku.com consumes the platform like any self-hoster.
  If carloku needs something, the platform provides it, and nobody works
  around the platform by hand on a box.
- Standing rule: AWS features are adapters. A deployment on one
  S3-compatible bucket plus hosts plus DNS must get the same durability.

## 2. Targets

| | Target | Notes |
|---|---|---|
| Data loss (RPO), any database | seconds to minutes | Litestream, as today for hibernating instances |
| Data loss (RPO), app files on disk | at most 1 hour | §5.3; H6's default snapshot interval is 15 minutes |
| Data loss, everything, if the AWS account is lost | at most 1 hour behind | the off-account copy, §5.5 |
| Downtime (RTO), one box | under 4 hours, by runbook | Paul: "nothing hypercritical" |
| Downtime (RTO), every box, or a whole region | one working day | same runbook, run per box; §8 |
| Proof | every copy restore-tested on a schedule, failures alert | a backup nobody has restored doesn't count |

The 1-hour file RPO and the 4-hour RTO are my call, sized to "a few hours".
Rev 2 keeps every target. The every-box row now names a whole region too,
because losing Ireland runs the same runbook (§8); Paul accepted that until
#251 (R7). One fact limits the account-loss row: it holds only for buckets
that have an off-account destination. Today that is the eu-west-1 buckets.
UK, US and AU get one each in their own country (R3); until those exist,
the row doesn't hold for them.

## 3. Goals, non-goals, anti-goals

**Goals**

1. Everything a box holds that isn't rebuildable from elsewhere has an
   up-to-date copy off the box: databases, app files, keys, box settings.
2. Everything in the AWS account that matters has a copy outside it.
3. A box can be rebuilt from those copies using platform verbs and a
   written runbook, and that has been rehearsed.
4. When any copy stops being current, an alert fires and reaches a person.
5. All of it is platform behaviour, on by default for new deployments. A
   self-hoster gets it by configuring a destination, not by copying
   carloku's scripts.

**Non-goals**

- Hot standby or automatic failover. Region HA without claims covers losing
  one box in a region (`2026-10-26-region-ha-without-claims-design.md`; P1a
  fd93024a, P1b-1 896977ad, P1b-2 bfc668c8, dead-holder backoff a67f3771).
  Cross-region failover is #251. This design is about losing nothing and
  being able to rebuild. §8 says what that gives when a region is lost.
- An AWS Organizations or multi-account setup for carloku.
- Backing up what is rebuildable: release binaries in `/opt/carlos/versions`,
  static sites in `/data/static` (served from the bucket), GeoIP data,
  certificates (republished from `control/certs/`), ClamAV signatures, and
  the forge's materialized repository trees (3.5 GB, rebuildable from its
  store and never replicated by design).

**Anti-goals** (would make this a failure even if it works)

- Any config on a box maintained by hand. IE's `/etc/litestream.yml` is
  the thing that dropped the console database, and it is still hand-edited
  (§4.2).
- A copy that no drill ever restores.
- An alert rule that can never fire. The lag rule is still wired to nil
  (`internal/host/metrics_loop.go:522`).
- Two Litestream writers on one database's WAL; it corrupts the replica.
- Requiring AWS for any of it.
- Secrets printed to terminals, logs, or SSM command history.
- A new per-box S3 poll. Readers ride the change index
  (`control/changes.json`, #336), and §9 states every loop's cost.
- An escrow that lets the holder of one key open a secret that key was never
  meant to open (§5.4).

### 3.1 Refused up front

Each of these is refused by name, with the reason, rather than handled. A
later slice may lift one; until then the refusal stands.

1. **`restore-box` without a recorded, enforceable fence** on the old box
   (§5.6). A stale heartbeat is not a fence.
2. **`restore-box` onto the dead box's reference.** The replacement always
   has a reference of its own (§5.6).
3. **`restore-box` for a group box.** Group boxes recover through region
   HA's takeover, never through `restore-box` (§5.6).
4. **Lease state from the copy.** The copier never copies `lock.json`, and
   no restore writes a copied one (§5.5, §8).
5. **A lost region's host coming back as itself.** It returns as a new
   host, with a new hostname, lifetime and lease, through the seeded-instance
   path (§8). The hostname history (#199) forbids reusing a hostname that
   held data, and this design does not add an exception.
6. **Restoring a lost region's hosts into an HA region.** They return as
   ordinary hosts and can be born HA again later (§8).
7. **More than one replicated database on a born-HA host,** and any file
   outside its files directory. The HA keep proof covers one database and
   one directory, so the rest is reported uncovered, and the host is not
   called durable (§5.1, §5.3).
8. **Files over 64 MiB** (`hostfiles.MaxFileBytes`). Reported uncovered
   with an alert; the host is not called durable. Chunking is a later slice
   (§5.3).
9. **Sealing a secret to a key some of whose holders may not hold it:** the
   release key, the relay masters and the console secrets key are never
   sealed to the deployment key (§5.4).
10. **A replication config the generator didn't write.** It is never taken
    over; its coverage is reported unknown (§5.1).
11. **Group identity on a fixed box.** host-env writes `CARLOS_BOX_REFERENCE=group`
    only in group mode (§5.4).
12. **"Current" from a drill.** A drill never says a replica is current:
    it reports restore integrity, replica age, and stale only when the
    source's counter is provably ahead. "Current" waits for a
    replication-position witness (#290) (§5.2).
13. **Restoring a version whose set doesn't verify.** Restore and `--at`
    never restore a pointer, release manifest, files manifest or inventory
    whose transitive set is incomplete in the copy; they fall back to the
    previous complete version and report it. A pass record is never taken
    as proof of completeness (§5.5).
14. **A fleet box restored by anyone but its owner.** Only the owner holds
    the fleet's key (§5.6).
15. **A launch or a key mint while a recovery hold is set.** A host whose
    record is `recovering` gets no registry row on any box, so nothing
    launches it and nothing mints for it, until an operator releases the
    hold after verification (§8).
16. **Publishing a platform-named file raw.** `<host>.env`,
    `<host>.config.env`, `<host>-sidecar.env`, `instance.key`,
    `report.token` and the other platform artifacts are never in a files
    publication as plain bytes. The trio goes only sealed; generated config
    and sidecar environments are regenerated from sealed configuration
    (§5.3).
17. **Replicating a group box's registry.** It is rebuilt, not restored
    (§5.1).
18. **Region recovery of a rootfs host.** `--from --recovery` does not
    recover it: the create door refuses a seeded create for a rootfs app
    (`internal/console/rootfs.go:309`), and record validation refuses any
    rootfs record that carries a seed (`internal/provision/runtime.go:59`).
    Its database and file backups still exist in the copy, so recovery is a
    manual redeploy plus a data import, a gap for a later slice (§8).

## 4. Where things stand (2026-10-30)

### 4.1 Done since the audit

| Date | What | Evidence |
|---|---|---|
| 2026-10-23 | `console.db`, a sidecar's database, a unit tenant's fourth instance database and two databases of a hand-run addr-route service added by hand to IE's `/etc/litestream.yml` (backup `.bak-20261023`). Restore-tested: integrity ok, 58 of 58 accounts. Interim only; §5.1 replaces the file. | the file, sha8 `ca435d3c`, last written 2026-10-23 08:45Z |
| 2026-10-23 | Paul ran `scripts/backup-to-1password.sh`: the 12 `/carlos/*` SSM parameters and four encrypted per-box archives (`/etc/carlos`, units and drop-ins, instance `.env` files, tenant seeds) into the Carloku vault. | carloku-infrastructure c863b70, on branch `durability-interim` |
| 2026-10-23 to 25 | Interim off-account copy, built to R1's shape. A Hetzner server (`offsite/` root, hel1) pulls with a read-only IAM user (`carloku-offsite-reader`: S3 list and get on carloku's buckets, Route53 read), encrypts with rclone crypt, and writes hourly to a Hetzner bucket made with versioning and object lock. Since cb460ae it copies only eu-west-1 buckets, keeping data at rest in its jurisdiction. | `durability-interim` 9d2fb95 to cb460ae; the reader's key was last used 2026-10-30 20:45Z (S3, eu-west-1); the root's state was last written 2026-10-24 22:56Z |
| 2026-10-25 | Noncurrent versions in all four data buckets expire after 7 days. Expired delete markers and abandoned multipart uploads are cleared. Before it, IE held 14.5 GB of current objects and was billed for 1,657 GB. | carloku-infrastructure #21 (7d915f7), platform #336 (606afcb9); live rule `expire-noncurrent` on each data bucket |
| by 2026-10-30 | Every box role is denied the release key. | platform module switch `deny_release_key_reads` (5698a8f5, 2026-10-25); live inline policy `deny-release-key-reads` on all four host roles, `explicitDeny` by simulation; carloku branch `release-key-deny` (8b5b9a8) is not merged, so the live policy was applied by hand |
| 2026-10-25 | carloku-infrastructure's README lists what a rebuilt box must get by hand; the flat-tier IMDS fence; bootstrap verifies its binary. | 5d40f45, 155c0e6, 989896a |

### 4.2 Live facts, 2026-10-30 (read only)

**IE** (`annie`, i-092c0c1eea75723cb, carlos v0.32.0):

- `/etc/litestream.yml` names 14 databases and runs Litestream v0.3.13, so
  history is 24 hours and the 7-day setting is ignored. It is hand-edited
  under a header from an older generator that says "do not hand-edit".
  Replicas sit under three hand-chosen prefixes of `carlos-data-ie`: `db/`
  (3), a unit tenant's (5) and an addr-route service's (6). The unit has run
  since 2026-10-23 11:03Z with no restarts.
- The replicas are current. `console.db`'s newest WAL segment was a minute
  old (20:51:01Z; latest snapshot 15:03Z). The box registry's was seconds
  old. The rest were written within the last six hours, as their databases
  changed.
- `carlos-restore-verify.timer` is armed. Bootstrap leaves it inert
  (`internal/host/bootstrap.go:178`), so it was armed by hand. Its last run,
  2026-10-30 00:00Z, exited 0 after 57 s. The verdict is published nowhere,
  and the unit's journal had no entries to read.
- 252 instance `.env` files; 64 were created or changed after the
  1Password snapshot. `host.env` changed on 2026-10-26. **So the 1Password
  archive is out of date for those files.**
- At least 6 databases under instance directories are not their instance's
  primary database and replicate nowhere. One is the 2.6 GB mailbox tree the
  audit found. `/data/blobs` is 1.1 GB.
- Hand-made units: the console; the mail tenant's relay, push relay and
  certificate refresh; the addr-route service's seven units and its own
  hourly media copy; the forge's hourly backup timer (last success 20:05Z).
  There is no `/etc/carlos/named-units.json`, so #114's delivery is not in
  use.
- The console has no `CONSOLE_HA_REGIONS`. No born-HA host exists on
  flagship, so none of P1a's files publication runs there.
- The hostname history (#199) has been active since 2026-10-27
  (`control/hosts-used/@mode` = `active`): a data-kind create may not reuse
  a hostname that held data. The seeds floor
  (`control/seeds-protocol.json`) is not published, so the seeded-instance
  doors are shut on flagship.

**UK, US, AU** (carlos v0.32.0): no `/etc/litestream.yml`, box-wide
Litestream inactive, no restore-verify timer. UK holds 16 instance
directories and 30 non-empty databases.

**Account:**

- No EBS snapshots in any of the four regions, and no DLM policy.
- Versioned: the deployment bucket, all four data buckets, both tofu state
  buckets. Not versioned: all 17 `carlos-store-*` buckets and the mail
  tenant's blob and deploy buckets. No bucket in the account has object lock.
- SSM: 12 `/carlos/*` parameters in eu-west-1, none changed since
  2026-10-06, so their 1Password copy is current. `/carlos/secrets-key` is
  also in eu-west-2, us-east-1 and ap-southeast-2. No host-env escrow
  parameters exist.
- Every box role can still read `/carlos/cli-update-key`,
  `/carlos/apt-signing-key`, `/carlos/dnsimple-token` and
  `/carlos/secrets-key` (simulate-principal-policy on the IE and UK roles).
- No flagship host role holds `s3:DeleteObjectVersion`, although the
  region-host module at IE's pin (v0.28.8) grants it on the data bucket.
  That is drift: the next full apply of region-ie adds it.
- The IE role's store Deny covers `s3:DeleteBucket` and `s3:CreateBucket`
  only (hand-fixed 2026-09-10). The module fix (`region-host-store-deny`,
  55157510) is not merged.
- Object counts, all versions (CloudWatch, 2026-10-30): deployment bucket
  2.70 M, IE data 377 k, UK data 141 k.

**Interim offsite.** The reader is in use hourly. It copies the deployment
bucket, the IE data bucket, the tofu state buckets, the 17 store buckets
and the mail tenant's buckets, all in eu-west-1. It does not copy the UK,
US or AU data buckets. Its script does not export DNS. The Hetzner side
(`_status/last-run.json`, the bucket's retention) can't be read with agent
credentials, so the copy's currency is unverified here. Its code is on a
local branch that has not been pushed.

### 4.3 Newer platform work that changes this design

- **Region HA without claims** (spec rev 6.1; P1a 2026-10-26, P1b-1
  2026-10-27, P1b-2 and the backoff 2026-10-30; dormant on flagship).
  Born-HA hosts run nested, with the Litestream lease as the single-writer
  guard. The lease owner names the box (`box/v1;ref=...;iid=...;pid=...`),
  and a graceful release writes a release marker into `lock.json`. They
  publish files, the H6 trio (`instance.key`, `report.token`, `<host>.env`)
  and wake state to `files/0/` under their hibernate prefix
  (`internal/activator/hafiles.go`): the trio and wake state within about a
  second, app files as a snapshot every 15 minutes. Several boxes share one
  region's data bucket. Group boxes never run unit records, platform
  records or non-hibernating socket routes (HA §6.1); only the fixed
  platform box does (IE, ruling H24). For this design: §5.1's prefix uses
  the box reference, box-wide replication and `restore-box` are for fixed
  boxes, and files and escrow reuse the HA publication.
- **That publication stores `<host>.env` unsealed.**
  `hostfiles.Publisher.put` (`internal/hostfiles/publisher.go:164`) writes
  the bytes as they are. Only the bucket's server-side encryption covers
  them. §5.4 seals them.
- **Fleet secrets key** (ea01d831, 2026-10-29, in v0.31.0). Each fleet has
  its own key, the platform never holds the private half, and
  `sealKeyFor(acct, app)` is the one key choice. An escrow for a
  fleet-placed host is sealed to the fleet's key, and only the fleet's owner
  can restore it.
- **Named-unit config delivery** (#114, bf4df27d, in v0.31.0). A stamped
  unit's config is rendered from the bucket to `/etc/carlos/apps/<host>.env`.
  A tenant unit that moves its secrets into sealed app config gets them
  back on a rebuilt box with no box backup. The base files
  (`/etc/carlos/units/<unit>.base.env`) and `named-units.json` are new
  box-only files.
- **Console config** (#453, spec approved 2026-10-28, not built). Console
  secrets will be sealed to a console-only keypair,
  `CARLOS_CONSOLE_SECRETS_KEY`, so boxes running tenants cannot open them.
  That key must never be escrowed to the deployment key.
- **Rootfs apps** (#366, Plans 1 to 4 in v0.31.0) replicate one database
  per instance, `CARLOS_DB`. Anything else a rootfs app writes in its
  instance directory has no copy.
- **Claims shelved** (Paul, 2026-10-25). `carlos system host-env` still
  requires `CARLOS_HOST_CLAIM` and `CARLOS_HOST_CLAIM_ORIGINS`
  (`internal/hostenv/hostenv.go:36-48`). HA's boot already writes host.env
  "minus CARLOS_HOST_CLAIM*" (HA §12.3). The module's
  `s3:DeleteObjectVersion` statement still cites claim Plan 2, but offline
  moves also delete exact versions (`internal/host/movesabort.go:288`,
  `movesinstall.go:711`).
- **#284 slice A** (memory cap sized from the database count, restart
  backoff, the `restarts@<unit>` alert) is still unmerged on
  `litestream-oom-284` (fa63c1ea, 2026-10-14). Box-wide Litestream on every
  box depends on it.
- **#290.** Two freshness designs failed Astra review. The thread proposed
  an embedded "proof sync" and three choices for the box-wide binary. Paul
  ruled R6 here on 2026-10-30: the daily drill plus proof sync now, the
  platform replicator as the next thread. A case added 2026-10-23: a tenant's
  import tool writes an instance's database from outside the instance, so
  the instance's own replicator never sees the writes. A freshness signal
  must catch "the database changed and its replica didn't", whoever wrote
  it.
- **Litestream's idle request cost.** The box-wide generator sets no
  `l0-retention-check-interval`. Litestream 0.5's default checks every 15
  seconds and LISTs L1 and L0 for every database, idle or not
  (litestream v0.5.14 `store.go:72`, `db.go:2555` and `:2577`): about
  11,500 LISTs per database per day. The embedded replicator already sets
  1 hour (`internal/lease/lease.go:115`). §5.1 does the same.

### 4.4 Still open

| Gap | Where | Since rev 1 |
|---|---|---|
| IE's Litestream config is hand-edited, runs v0.3.13 (24-hour history), and nothing regenerates it | IE | unchanged |
| No box-wide Litestream, so a non-hibernating instance has no backup | UK, US, AU | unchanged |
| Databases beside an instance's primary are unreplicated: at least 6 on IE, one a 2.6 GB mailbox tree; a rootfs app's extra databases likewise | all | rootfs added |
| App files have no copy: `/data/blobs` (1.1 GB), other apps' blobs | all | HA's publication exists for born-HA hosts only, and flagship has none |
| Instance `.env` files exist only on their box (252 on IE; 64 changed since the 1Password snapshot) | all | the snapshot ages |
| Box-only operator secrets (relay masters, release env, the mail tenant's push keys, host.env) are copied only by the dated 1Password snapshot, and host.env changed after it | IE, all | unchanged |
| host-env escrow is unusable outside HA groups: it requires claim switches and refuses credentials such as the DNS token | all | claims shelved, so the requirement is obsolete |
| Signing keys and peppers: SSM in one account, plus 1Password | account | 1Password copy current |
| Off-account copy exists only for eu-west-1 buckets, by an interim rclone job whose code is unpushed | account | new: interim live |
| `carlos-store-*` (17) and the mail tenant's buckets aren't versioned | account | unchanged |
| `s3:DeleteObjectVersion` on the whole data bucket in the module; absent from the live role (drift) | module, IE | the reason is now moves, not claims |
| The store Deny's module fix is unmerged; a full apply would deny `s3:DeleteObject` again, which stops lease releases and Litestream's retention | module | unchanged |
| No EBS snapshots | all | unchanged |
| No alert for Litestream down, a failed or missing drill, a stale replica or an unreplicated database; restore-verify publishes nothing and is armed only on IE; hibernate-verify is inert | all | IE drill armed |
| Every box role reads the CLI-update and apt signing keys and the DNS token | account | release key now denied |
| No restore-box verb, no box-loss runbook, never rehearsed | all | unchanged |
| Hand-made units on IE aren't in any repo. The mail user's IMDS allowance is a separate script run by hand (`allow-imds-user.sh`), not part of `harden-host.sh` | IE | README lists them |
| The forge's instance replica stopped 2026-08-08; an hourly backup timer from an unmerged branch covers it | IE | timer succeeding |

## 5. The design

Seven workstreams. §6 orders them so that escrow, a minimal fenced restore
and a rehearsal land first.

### 5.1 The platform owns the whole replication set

The box-wide replication config is generated, kept current automatically,
and covers every database on the box. Every replicated set has a durable
inventory, so a restore after total disk loss knows what to bring back.

- **Routes can name more than one database.** DBPath becomes a list. Any
  entry may be a directory, meaning every non-empty `*.db` beneath it (the
  existing `treeDBs` rule), for any backing, not just `BackingUnit`. Set by
  `carlos add --db` (repeatable) and a new `carlos route --db` for addr
  routes. This lets a unit tenant with a tree of databases in its state dir,
  and a hand-run service proxied by addr with databases in its own data
  directory, be described.
- **Non-HA nested instances replicate their whole instance directory's
  databases.** For a nested instance that is not born HA, exec or rootfs,
  every `*.db` under `/data/instances/<id>/` is claimed, not only
  `<host>.db`. That fixes the mailbox-tree case and lifts rootfs's
  one-database limit for non-HA hosts. The activator's embedded replicator
  runs one Litestream database per file, under the instance's one lease.
- **Born-HA hosts stay single-database** (§3.1 item 7). The HA release
  marker and keep proof carry one TXID and one database identity
  (`internal/hafresh/lock.go:16`, `keep.go:86`), and HA's restore restores
  only the primary (`internal/activator/hawake.go:434`). Extending that
  proof to a set is HA's own design, with its own review budget. The other
  choice, never keeping a secondary and always restoring it, still needs
  the set inventory and a marker change for the final syncs, so it is not
  simpler. So any other database in a born-HA host's instance directory is
  reported uncovered, with an alert, and the host is not called durable.
  Flagship has no born-HA hosts, so nothing that works today regresses.
- **The inventory.** Every replicated set has one durable inventory object,
  written by compare-and-swap before a new member's first replication
  starts:
  - a non-HA host's at `<hibernate prefix>/dbs.json`;
  - a box's box-wide set at `boxes/<ref>/dbs.json`.

  Each member has its own replica subprefix: the primary keeps the
  replica location it has today, and every other member replicates under
  `<prefix>/dbs/<member>/`, where `<member>` is its path relative to the
  instance directory (or, box-wide, its full path), escaped. A member leaves
  the inventory only when its file has been gone for 24 hours, and then its
  replica is kept for the 7-day window like any noncurrent data.
- **Whole-set restore.** A restore reads the inventory and restores every
  member, or fails naming the members it could not restore. A non-HA host
  whose local primary is present keeps today's local-copy rule for the
  whole set (HA A1). A restore never brings back a subset as if it were
  the whole.
- **The box-wide exclusion is `ActivatorLeased()`**
  (`internal/registry/runtime.go:45`). Box-wide replication never claims a
  database of a route the activator leases, resident rootfs instances
  included. The rail test `TestReplicationRailFollowsActivatorLeased` keeps
  it so.
- **Each box replicates under its own prefix,** `boxes/<ref>/` plus the
  full path, in its region's data bucket. `<ref>` is the box reference of
  HA §4.1: a fixed box's status label, a group box's `g-<hash>`. Several
  boxes share a region's data bucket, and a rebuilt box has a new reference
  (§5.6), so it never writes into the dead box's lineage. The 0.5.15 cutover
  (below) starts new lineages anyway, so this is the one free moment to
  choose the scheme. My call.
- **The generator runs itself.** The agent re-runs the `ops litestream`
  generation on route changes and every 10 minutes, from the local
  registry and filesystem only, writes the inventory first, and restarts
  the replicator only on "changed". It always claims the box registry on
  every fixed box, fleet boxes included (§5.6 needs it). The shrink guard
  stays. A shrink still needs an operator decision, and it now raises an
  alert instead of failing quietly in a log. A config without the
  generator's header is never taken over (§3.1 item 10): coverage is
  reported unknown, which alerts.
- **Group boxes replicate nothing box-wide** (§3.1 item 17). They run no
  unit records, platform records or non-hibernating socket routes (HA
  §6.1). Their registry is rebuildable: its rows are adopted from the
  region's records, and every born-HA host's state is in S3 under its
  lease and files publication, so a replacement group box rebuilds it by
  adoption and recovers hosts through region HA's takeover. So on a group
  box the generator writes no config, and bootstrap does not install or arm
  box-wide Litestream or `restore-verify`, its drill; §9 counts 0 requests
  for them. Tenant replicas on group boxes are a different matter: they
  keep their scheduled `hibernate-verify` (§5.2).
- **Every fixed box runs box-wide Litestream.** The unit keeps
  `ConditionPathExists=/etc/litestream.yml`. Bootstrap installs the pinned binary
  (0.5.15, checksum-verified, from the release bucket rather than GitHub),
  writes `/data/litestream.env`, and enables the unit. The unit runs as
  root with `CAP_DAC_OVERRIDE`, `CAP_DAC_READ_SEARCH`, `CAP_FOWNER` and
  `CAP_CHOWN`: IE's hand-made `user.conf` drop-in, moved into the shipped
  unit. `CAP_CHOWN` is there because when root is the first to open a
  database whose `-wal` and `-shm` are missing, SQLite chowns them to the
  database's owner; without it they stay root-owned and the app can't write
  them.
- **Two preconditions.** #284 slice A lands first, so a box with many
  databases doesn't OOM-loop unseen. The generated config sets
  `l0-retention-check-interval: 1h` and the same L1 interval as the
  embedded replicator, so an idle database costs about 50 requests a day,
  not 11,500 (§9).
- **Cutover on the Irish box** happens once the generator describes
  everything the hand file names. Moving 0.3.13 to 0.5.15 changes the
  replica format, so every box-wide database starts a new lineage under
  `boxes/<ref>/`. The old 0.3 replicas under the hand prefixes stay until
  the new ones have passed a restore drill, then are deleted; the 7-day
  noncurrent rule removes them for good. The plan written on 2026-08-15
  (`2026-08-15-flagship-litestream-0.5-upgrade.md` in
  platform-infrastructure) is the starting point.

### 5.2 Proof: drills and alerts that fire

Every recovery source this design claims gets recurring proof and a
failure signal that does not depend on the box or console that failed.

- **Database drills on every box with replicas.** `restore-verify` and
  `hibernate-verify` leave bootstrap's inert list once §5.1 lands, and are
  armed wherever there is something to verify. `restore-verify` checks the
  box-wide set, so it runs on fixed boxes only. `hibernate-verify` checks
  the activator-owned tenant replicas (`HibernatingHosts`,
  `internal/ops/hibernate_verify.go:45`), so it runs on fixed and group
  boxes alike. On a group box, where every box adopts every host of the
  region, each host is verified by one box only: its HRW box over
  serving(region) (HA A10), the same deterministic choice HA already uses
  where nothing else picks a box. Every other box skips that host, so the
  work is spread and not duplicated.
- **The drill reports integrity and age, never "current"** (§3.1 item
  12). Counter equality cannot prove currency: the header's change counter
  moves only at checkpoint, and SQLite doesn't promise it moves for every
  transaction, so a stale replica and its source can hold equal counters.
  For each database the drill reports:
  - **restore integrity:** the whole inventory restored, `integrity_check`
    ok, a non-empty schema;
  - **replica age:** the time of the newest replica object;
  - **stale,** only when proved: the source's counter is ahead of the
    restored copy's (`internal/ops/freshness.go`'s existing stale arm).
    Counters only grow, so that is evidence; equality is not.
  Anything else is **freshness unknown**. "Current" waits for a
  replication-position witness, which R6 leaves to the platform
  replicator thread. The alert
  for repeated unknowns stays: a database unknown with a replica age over
  24 hours for three drills in a row raises one, and a proved stale raises
  one at once.
- **Verdicts are published** to `control/verify/<ref>.json`, one PUT per
  box per drill, under a change-index scope, so the console reads them on
  change and shows them.
- **The operator archive is checked on a schedule.** Each run of the
  1Password script also writes `control/backups/<ref>.json` with the
  operator's own credentials: per saved file, its path and the sha256 of
  its contents (never a value) and the time saved. Each box's agent reads
  that object on its change-index scope, compares it with the files on
  disk, and publishes in its edges file "operator archive behind since
  <time>" or "no archive record". The copier reads edges files on every
  pass anyway and alerts when a box's archive has been behind for more than
  7 days, or has no record. Delivery is the copier's, outside AWS.
- **The copy is restored on a schedule.** A second small server, the drill
  host, holds the offsite private key (R5), read-only credentials for the
  backup bucket, and write credentials for one separate status bucket,
  `<destination>-status`, which holds nothing else. It has no AWS
  credentials at all. Weekly it runs `carlos ops offsite restore` into
  scratch (§5.5's restore-time checks choose what restores), decrypts, and
  restores `console.db`, the box registry, three random hosts' database
  sets and files, and one random store object, then runs the database
  drill's checks. It writes its verdict to `drill.json` in the status
  bucket and alerts on failure itself. The copier reads that bucket and
  alerts if the verdict is more than 8 days old. Backup data stays
  read-only to the drill host, and neither the copier nor any box ever
  holds the private key.
- **Delivery that doesn't need AWS, and that outlives the console box.**
  SNS stays the AWS adapter (it has delivered the agent's own rules since
  2026-10-05). The webhook URL becomes a sealed box secret (§5.4), so a
  non-AWS deployment has a supported path. The copier checks each box's
  edges file (a fleet box's status snapshot) on every pass and alerts, from
  outside AWS, when one is more than 15 minutes old. That catches losing
  any box, the console's included, at no request cost to any box. An
  optional `CARLOS_HEARTBEAT_URL`, pinged every 5 minutes, serves
  deployments with no copier. My call.
- **New alert rules:**
  - box-wide Litestream not active, or restarting (#284 slice A's
    `restarts@<unit>`)
  - a drill failed, or hasn't run in 36 hours; a proved stale replica;
    freshness unknown with a replica age over 24 hours, three drills in a
    row
  - a database on disk that no replication claims, older than 15 minutes
    (the generator's "claimed by no route" list, turned into an alert)
  - replication coverage unknown (a config the generator doesn't own)
  - a host not durable: a member uncovered (§3.1 items 7 and 8)
  - a shrink the guard refused
  - an escrow or files publication failing for more than 15 minutes
  - the copy's last finished full pass more than 2 hours old (§5.5)
  - file publications more than 2 hours behind
  - from the copier: a box silent for 15 minutes, an operator archive
    behind for 7 days, a drill verdict older than 8 days
- **Replica freshness** between drills follows R6: the daily drill is the
  box-wide signal, and hibernating instances get the embedded "proof sync"
  from #290 (an agent-started `Replicator.SyncAndWait` that returned nil
  proves the replica held everything in the database when it started). The
  platform replicator, which would give box-wide databases the same proof,
  is the next thread.
- **The lag rule's nil wiring** (`metrics_loop.go:522`) is removed, since
  the freshness signal replaces it. My call.

### 5.3 App files on disk

Apps write files beside their databases: mailboxes, uploads, blobs. Paul
ruled H6 for region HA (2026-10-26): "Files durability follows the paid
plan: continuous on the top plan, snapshots on the bottom one, as a per-app
setting." P1a built the mechanism, for born-HA hosts only. Paul ruled R2:
H6 file publication applies to every host. This design reuses that
mechanism.

- **The file inventory.** One rule, the layout package's own, decides
  which entries are a host's (`internal/layout/extras.go`: `belongsTo`,
  `ownerOf`, `ScanExtras`, `FlatLeftovers`, `UnattributedEntries`):
  - **nested:** every entry of the instance directory, which is the files
    directory `<host>/` and every sibling tree such as `<host>-blobs`;
  - **flat:** every entry of `/data` that the flat naming rules give to
    this host by the longest-host rule: `<host>/`, `<host>-*`, `<host>.*`
    and the activator's prefix forms;
  - **excluded, in both:** whatever the classification below does not
    mark publishable.
- **One classification of what a publication may carry** (§3.1 item 16).
  It lives in `internal/layout`, beside the names it classifies (the nine
  artifacts in `artifactNames` and `flatFiles`/`nestedFiles`,
  `internal/layout/plan.go:98`; `fixedNames` and `fixedSuffixes`,
  `extras.go:81`, `:96`), as one function every publication's walk calls
  for every path before staging it. It gives each path one class:
  - **app:** published as bytes. Only entries the app made: the files
    directory's contents and sibling trees, minus everything below.
  - **sealed:** `<host>.env`, `instance.key` and `report.token`. Never
    published raw; published only as §5.4's sealed platform items.
  - **regenerated:** `<host>.config.env` (`internal/activator/paths.go:52`,
    decrypted values, `internal/appconfig/materialize.go:54`) and
    `<host>-sidecar.env`. Never published; every box renders them from
    sealed configuration, as HA §8.1 already says.
  - **replicated:** the inventory's databases with their `-wal`, `-shm`,
    `.corrupt` and Litestream dot-directories. Litestream's, never files'.
  - **never:** sockets, pid and lock files, and any name with one of the
    platform's fixed per-host shapes that the classes above don't name.
  **Guard tests.** A table test runs every artifact name, under both
  layouts, plus the trio paths, through the classifier and fails unless
  each is sealed, regenerated, replicated or never; it also fails when
  `artifactNames` or `fixedSuffixes` gains an entry the table doesn't list.
  A `go/ast` inventory test fails if any call that stages app bytes into a
  `hostfiles.Publisher` is reached without the classifier's verdict. HA's
  existing skips (`snapshotSkip`, `trioOnly`, `hafiles.go`) become calls
  of the same classifier.
  The publisher today opens only `<instance dir>/<host>/`
  (`internal/activator/hafiles.go:371`). For non-HA hosts it publishes
  every inventory entry into one manifest, with paths relative to the
  instance directory (nested) or `/data` (flat).
- **Born-HA hosts publish their files directory only** (§3.1 item 7). The
  HA files digest covers that directory and the platform files, so a
  sibling outside it could change after release without breaking the keep
  proof. A sibling tree on a born-HA host is reported uncovered with an
  alert, and the host is not called durable, until HA's digest covers it.
- **Large files.** `hostfiles` skips any file over 64 MiB
  (`internal/hostfiles/manifest.go:21`, `MaxFileBytes`). Rev 3 doesn't add
  chunking (§3.1 item 8). A skipped file is reported uncovered by name in
  the host's durability status, with an alert, and the host is not called
  durable. Streaming or chunked publication is a later slice.
- **"Durable" means complete.** A host is durable only when every database
  in its inventory replicates and every file inventory entry is in a
  current publication. Anything uncovered is named in the instance list
  and in `carlos instances`.
- **Cadence** is HA §8.3's: `files_durability` per app, `snapshot` by
  default (a full publish every `files_snapshot_interval`, 15 minutes, when
  a local digest says the tree changed) or `continuous` (10 seconds,
  N-HA5). The H6 trio is §5.4's escrow.
- **Non-HA hosts keep today's local-copy rule** (HA A1). A wake restores
  files only into a missing or empty location, never over a local tree. On
  HA boxes the release-marker rule (HA §5.3) applies unchanged.
- **Box-level sets.** Unit tenants' state directories, directories an addr
  route declares with a new `--files` flag, and every entry
  `UnattributedEntries` names (the flat layout's shared `/data/blobs`)
  publish as named sets under `boxes/<ref>/files/<name>/`, same publisher,
  same 64 MiB rule.
- **Point in time.** The manifest is replaced by compare-and-swap and the
  data buckets keep noncurrent versions for 7 days. So
  `carlos instances files restore <host> [--at <time>]` reads the manifest
  version current at that time, and gets the same 7-day window the
  databases have.

### 5.4 Keys and box settings

One rule decides where each secret goes. **A secret is sealed to a key
only if every holder of that key may already hold the secret.** Anything
else is operator-held.

- **Instance `.env` and the H6 trio.** These are the files publication's
  env item and trio (§5.3), sealed before upload with `appconfig.SealBound`
  (bound to account and app) to the key `sealKeyFor(acct, app)` picks: the
  deployment key on platform boxes, the fleet's key for a fleet-placed
  host. That applies to born-HA hosts too, a change to P1a's path that
  needs a census card. Every host with a hibernate prefix, flat or nested,
  publishes them on change. A box mints a key or token only after the
  bucket says there is no escrow for the host (HA §7.3's rule), so a
  rebuilt box restores the old key instead of minting a new one over sealed
  data. A failed escrow write holds the first launch, which already depends
  on the bucket for its artifact. The copy outside the account therefore
  never receives a plaintext `.env` (§5.5).
- **`host.env` has two explicit modes.** `carlos system host-env` today
  stamps `CARLOS_BOX_REFERENCE=group` unconditionally
  (`internal/hostenv/hostenv.go:335`) and its allowlist leaves out the
  settings that select a box's authority (`hostenv.go:50`). Rev 3:
  - **group mode** is today's behaviour, for group boxes only;
  - **fixed mode** (`--fixed <ref>`) stamps the fixed box's own reference
    and also reads a per-box scope, `/carlos/<deployment>/box/<ref>/*`,
    written only by an operator. That scope may carry the per-box settings
    the shared allowlist leaves out on purpose: tunnel and fleet identity
    (`CARLOS_TUNNEL_HOST`, `CARLOS_FLEET`), address overrides, the data,
    opt and deployment directories, and the relay's settings. A name
    outside the fixed-mode list is refused, as today.
  - `CARLOS_HOST_CLAIM` and `CARLOS_HOST_CLAIM_ORIGINS` leave the required
    list in both modes (claims are shelved); `CARLOS_REGION_HA` becomes
    optional.
  - **Restored separately, never through host-env:** credentials (the DNS
    token, the alert webhook), which are operator-held or sealed box
    secrets below; and a fleet box's `host.env`, which holds the fleet's
    key and is the owner's, never in the deployment's SSM.
  - SSM is the AWS adapter. Without AWS the operator holds the copy. Rev
    1's bucket-sealed fallback stays dropped: host.env carries
    `CARLOS_SECRETS_KEY`, so sealing it to that key is circular.
- **Sealed box secrets** at `control/box-secrets/<ref>/<name>.sealed`,
  sealed to the deployment key, hold only values every box may hold: the
  alert webhook URL and the heartbeat URL. Bootstrap restores them.
- **Operator-held, in 1Password through the script:** the release key, the
  CLI-update and apt signing keys, the scan tag key, the DNS token, the
  peppers, the relay masters and the release env, the console secrets key
  once #453 builds it, and any named-unit base file that carries a
  credential. Each of these opens more than the deployment key does, so
  sealing it to that key would hand it to every box (§3.1 item 9). The
  platform documents the list in the runbook. §5.2's scheduled check
  alerts when the archive falls behind.
- **Tenant secrets the platform doesn't own** (the mail tenant's push keys,
  the addr-route service's seeds) belong in the tenant's sealed app config.
  With #114 a named unit's config is delivered from the bucket, so a
  rebuilt box gets it back. Until each app moves, the 1Password script is
  their copy. That's carloku's housekeeping, not a platform feature.
- **Narrow who can read `/carlos/*` SSM.** The release key is done (§4.1).
  What remains: per-box parameter scope (`scope_ssm_parameter_reads`,
  5698a8f5), so a box reads only the secrets key, its region's parameters
  and, on a fixed box, its own per-box scope; HA §12.2 already scopes group
  boxes to `/carlos/<deployment>/<region>/*` and `/shared/*`. Carloku
  merges `release-key-deny` and turns the scope on with its next module
  pin.

### 5.5 The copy outside the account

Ruling R1: a Hetzner server pulls the copy. The interim (§4.1) has that
shape with rclone. A platform verb replaces the rclone job and runs on the
same server.

- **Where it runs.** `carlos ops offsite` runs on any Linux host with the
  carlos binary that is not a box of the deployment. It reads the source
  with a read-only identity (an IAM user on AWS) and writes the destination
  with its own credentials. No box role widens. Its one write into the
  source is `control/offsite.json` in the deployment bucket (one PutObject
  grant on that key, nothing else). That refines R1's "read-only" by one
  key, so the deployment can see the copy's age. My call; without it, only
  the copier knows how far behind it is.
- **What it copies:** the deployment bucket, every data bucket in the
  destination's jurisdiction, every `carlos-store-*` tenant bucket, and
  anything named in `CARLOS_OFFSITE_EXTRA` (on carloku: the tofu state
  buckets and the mail tenant's buckets). `CARLOS_OFFSITE_REGIONS` names
  the source regions one destination takes, as the interim's
  `OFFSITE_REGIONS` does. There is one destination per jurisdiction (R3):
  the EU buckets go to Hetzner, and UK, US and AU each go to an
  S3-compatible provider in that country, one copier configuration per
  destination. **It never copies `lock.json`** (§3.1 item 4):
  lease state belongs to the deployment that wrote it, and a restore
  installs its own (§8).
  It never copies an object a files manifest version names through a raw
  secret item (`pubclass.IsRawSecretItem`; Paul, 2026-10-31).
- **Discovery is complete within the RPO.** A rotating full scan lists
  every eligible bucket (one `ListBuckets` per scan finds new store
  buckets) and every prefix, and completes every 45 minutes. Prefixes that
  changed in the last scan are also re-listed every 15 minutes. So a newly
  active prefix, or a new store's first upload, reaches the copy within one
  scan plus one pass: under an hour. At today's counts (3.1 M objects,
  versions included, an upper bound for a current-object listing) a full
  scan is about 3,100 LIST pages, so 99,200 a day, plus a separate
  allowance for relists (§9). When a full
  pass finishes, the copier records "a full pass finished at T" in
  `control/offsite.json` and at the destination. That age is what alerts
  use, and it is all a pass record means: restore never trusts it for
  completeness (§3.1 item 13). When the
  counts outgrow the budget, the scan period stretches, and the RPO for a
  newly active prefix becomes that period. Paul accepted that (R8), with an
  alert when the period passes 4 hours.
- **Copying tracks no dependencies.** The copier copies objects as they
  appear, each as itself, in whatever order discovery finds them:
  immutable payloads (LTX files, files-publication objects, release
  artifacts) and the objects that name them (channel pointers, release
  manifests, files manifests, `dbs.json`) alike. Every source read is
  conditional (`If-Match` on the listed ETag), so each copied object is one
  consistent version; a 412 is retried next pass. Each copied version
  carries its source time, in its receipt and in sealed destination
  metadata, which is what `--at` compares. Destination versioning keeps
  the earlier versions of every mutable object.
- **Completeness is checked at restore, by the code that checks it today.**
  `restore` and `--at <time>` choose, for each mutable object, the newest
  version (at or before `--at`) whose complete transitive set is present in
  the copy and verifies:
  - **app channels:** the pointer, verified by `verifyPointer`
    (`internal/release/release.go:571`, the single parse site for
    pointers); then its release manifest, checked against the pointer's
    digest by `CheckManifestDigest` (`internal/release/digests.go:29`);
    then every artifact that manifest names, each against its `SHA256` and
    `Size` (`Artifact`, `release.go:138`). A rollback target in the
    pointer's `History` is kept only where its own manifest and artifacts
    verify the same way; the others are reported, and rollback to them is
    refused after restore.
  - **files publications:** the manifest, checked by `ValidateManifest`
    (`internal/hostfiles/manifestcheck.go:10`) and `checkManifest`
    (`internal/hostfiles/restore.go:275`); then every object it names,
    each against its SHA-256 and size by `fetch` (`restore.go:324`).
  - **database inventories:** the newest `dbs.json` version whose every
    member restores.
  - **Litestream replicas:** Litestream's own restore planning, which needs
    a contiguous LTX chain, to the newest TXID the copy's files reach.
  If the newest version is incomplete, restore falls back to the previous
  complete one and reports each fallback: the object, the version used and
  how much older it is. Nothing restores a version whose set does not
  verify (§3.1 item 13).
- **Receipts across encryption.** Ciphertext has different bytes, size and
  ETag, so source and destination are never compared directly (as
  `internal/lease/mirror.go:111` already does with receipts). Each copied
  object has a receipt: source bucket, key, version or ETag, size; and
  destination key, version and ETag. "Unchanged" means the listing's
  source identity matches the receipt. Receipts live in a local database on
  the copier, so they cost no requests. A rebuilt copier with no receipts
  re-copies everything once, which restore's checks make safe.
- **Deletions** are copied as delete markers. Earlier versions stay until
  the retention period (14 days, R4) expires them, so restore's fallback has
  something to fall back on for that long. My call.
- **The destinations** (R3). For the EU, Hetzner Object Storage in hel1
  (R1: "we use our Hetzner account"). The bucket exists, versioned, with
  object lock enabled at creation; its default retention is set to
  compliance mode, 14 days (R4), so nobody, Paul included, can delete a
  locked version early. In-account point-in-time history stays 7 days. For
  UK, US and AU, the step 7 plan picks an S3-compatible provider in each
  country, with versioning and compliance-mode object lock, and Paul
  approves each provider.
- **Encryption** (R5): every object, and every destination object name, is
  sealed client-side before upload to a dedicated offsite keypair. The
  copier holds only the public half, which cannot decrypt anything already
  at the destination; the private half lives only in 1Password and on the
  drill host. The destination holds only ciphertext. The copier still
  reads plaintext from the source and handles it before sealing, so the
  copier is trusted with source reads.
- **Configuration:** `CARLOS_OFFSITE_ENDPOINT`, `_BUCKET`, `_REGION` and
  `_REGIONS` plus credentials, on the copier. Not `CARLOS_S3_ENDPOINT`:
  that's process-wide and would redirect the source.
- **It watches the boxes** (§5.2) from the edges files it reads anyway, and
  delivers its own alerts from outside AWS. The console's metrics read
  `control/offsite.json` hourly and alert when its last finished full pass
  is over 2 hours old, so each side watches the other.
- **Restore:** `carlos ops offsite restore --to <bucket> [--at <time>]`
  writes the versions the checks above chose into a new bucket, never
  `lock.json`, with its fallback report. It is how a new account, region
  or provider is seeded (§8).
- **DNS:** the copier exports each zone's records through the DNS provider
  interface (Route53 on carloku) into the copy, daily. Rev 1 had the
  console do this; moving it adds no job and no request to any box.

### 5.6 Rebuilding a box

- **Which boxes.** `restore-box` is for fixed boxes: the platform box,
  single-box regions and fleet boxes. It refuses a group box outright
  (§3.1 item 3): a group box in an HA region is replaced by its Auto
  Scaling group, holds nothing that isn't already in S3, and its hosts
  come back through region HA's takeover (HA §9).
- **The fence comes first.** A stale edges file proves only that the agent
  stopped publishing; tenant processes may still run. So `restore-box`
  refuses unless the old box has a **recorded, enforceable fence**
  (§3.1 item 1). `carlos system fence <old ref>` records it at
  `control/fences/<old ref>.json` (`{ref, iid, kind, evidence, by, at}`):
  - **AWS adapter:** an explicit deny-all inline policy, `carlos-fence`,
    on the old box's instance role, conditioned on
    `ec2:SourceInstanceARN` naming the old instance, so a replacement that
    shares the role is not fenced too. IAM is global, so this works while
    the old box's region is down, and IAM evaluates each request, so
    credentials the old box already holds are denied as well. The verb
    records the policy and a `simulate-principal-policy` result showing
    `explicitDeny` for the old instance's context. It also stops (or
    terminates) the old instance whenever its region's API answers.
  - **Provider-neutral core:** the operator revokes or rotates the old
    box's storage credentials with the store's provider, then records what
    was revoked (`carlos system fence <old ref> --manual "<what>"`). The
    verb records the operator's statement; it cannot check it.
  - **The fence stays** until an operator retires the old box
    (`carlos system fence retire <old ref>`), after its instance is
    terminated and its disk destroyed or wiped.
- **With the fence in place,** the old box can no longer renew a lease or
  write a replica, so the replacement takes over non-HA hosts' leases on
  expiry under today's rules, and nothing else about lease takeover
  changes.
- **`carlos system restore-box --from <old ref>`** brings a fresh box up as
  the dead one. It refuses unless the new box's reference differs from the
  old one (§3.1 item 2). It keeps the agent (`carlos-edge`) and the
  registry snapshot publisher stopped, with their units masked, until the
  last step finishes, so nothing publishes or serves half-installed. In
  order it restores:
  1. `host.env`: fixed mode from SSM, or the operator's copy
  2. operator-held secrets, from 1Password (a runbook step for a person)
  3. sealed box secrets
  4. the registry: on a platform box from its latest snapshot; on a fleet
     box, whose snapshot publisher is skipped
     (`internal/host/snapshot_loop.go:194`), from its box-wide replica (§5.1
     always claims it)
  5. every member of the box-wide inventory under `boxes/<old ref>/`: the
     console, unit tenants, addr-route services and non-hibernating
     instances (on IE, until the cutover, the three hand prefixes instead)
  6. box-level file sets, and non-hibernating instances' files and `.env`
     escrows

  Then it unmasks and starts the edge, and the box replicates under its own
  new reference. Hibernating instances restore themselves on first wake,
  as today, with their inventory, files and `.env` alongside.
- **Fleet boxes.** A fleet box replicates under `boxes/<ref>/` in the
  bucket and prefix it already writes to, with its own box credentials,
  and its escrows are sealed to the fleet's key. Only the owner holds that
  key and those credentials, so only the owner runs `restore-box` for a
  fleet box (§3.1 item 14), with the fence recorded the same way.
- **Hand-made units on IE** move into code. The console unit is the
  platform's to ship, since the console is part of the platform; #453
  delivers its config. The tenant services (the mail relay, push relay and
  certificate refresh, the addr-route service's units, the forge's backup)
  move into `carloku-infrastructure` as files plus an install script. The
  mail user's IMDS allowance moves from `allow-imds-user.sh` into
  `harden-host.sh`.
- **EBS snapshots:** a daily DLM policy on every carloku box, 7 days kept,
  in `carloku-infrastructure`. Carloku's AWS-only safety net. It catches
  anything this design missed, and it's not a platform feature.
- **Runbook** in `carloku-infrastructure/RUNBOOK-box-loss.md`, built from
  the README's list of hand-built state (5d40f45), using only platform
  verbs. It covers losing a region (§8).
- **Rehearsal:**
  - First, with §6 step 3: fence and rebuild a dev box
    (`carlos-dev-*`, account 640012953448) from nothing, timed.
  - Then restore one carloku database and one instance's files from the
    Hetzner copy alone (the drill host does this weekly from then on).
  - Then §8 on dev: restore dev's platform box into a second region from a
    copy, and bring one host back through `--from`, timed.
  - No live flagship box is destroyed to rehearse.

### 5.7 Smaller fixes

- **Version the `carlos-store-*` buckets** at creation (`EnsureBucket`;
  "Nothing here ever calls PutBucketVersioning",
  `internal/objstore/aws.go:209`), with a 30-day noncurrent-version expiry,
  and backfill the 17 existing ones and any adopted bucket. The console's
  bucket-delete path must first delete every version and delete marker, or
  deleting a store breaks (#356). That lands before or with the
  versioning. Store objects are uploads that are rarely rewritten, so 30
  days costs little, unlike the data buckets' constant churn. Version the
  mail tenant's buckets in tofu.
- **Narrow `s3:DeleteObjectVersion`** in region-host
  (`infra/modules/region-host/main.tf:187-191`) to what offline moves
  delete: the move's snapshot prefix (`moves.SnapshotsPrefix`) and
  build-state keys. The claim reason is gone. Land it before carloku's next
  full apply of region-ie, which would otherwise add the unscoped grant.
- **Merge the store-Deny module fix** (`region-host-store-deny`,
  55157510). Today's module puts `s3:DeleteObject` back in the Deny on a
  full apply, which stops lease releases and Litestream's own retention
  (flagship 2026-09-09, dev 2026-10-29).
- **Data-bucket noncurrent lifecycle: done** (7 days, §4.1). IE's rule is a
  hand block in carloku's `data-lifecycle.tf` because the deployment-buckets
  pin lacks it; drop the block when the pin moves.
- **The forge's backup.** Once §5.1 lets it declare a tree of databases,
  it's ordinary replication, and the hand timer retires.
- **Leftovers** the generator lists as unclaimed (renamed instances,
  purge backups, rehearsal copies) are removed after a check.

## 6. Order

Each slice delivers usable behaviour with its prerequisites inside it.

| Step | What | Who | Size | Status, 2026-10-30 |
|---|---|---|---|---|
| 0 | `console.db` and four others replicating; the 1Password script | carloku ops | | **Done** 2026-10-23. Still current: `console.db`'s WAL a minute old, daily drill passing |
| 1 | Run the 1Password script | Paul | minutes | **Done** 2026-10-23. Now stale for 64 instance `.env` files and host.env: re-run it now |
| 2 | Commit and push the script and the `offsite/` root; IMDS allowance into `harden-host.sh`; EBS snapshots (DLM); version the mail tenant's buckets | carloku ops | small | **Partly done.** Both committed on `durability-interim`, which is unpushed and unmerged. The allowance is scripted but separate. DLM and versioning not started |
| 2a | Interim off-account copy (rclone, hourly); set the Hetzner bucket's default retention to compliance mode, 14 days (R4) | carloku ops | small | **Done** for eu-west-1 buckets, 2026-10-24/25. Default retention not yet set; UK, US, AU not copied until their destinations exist (R3, step 7) |
| 2b | Publish the seeds floor (R7) | carloku ops | small | **Not started.** An operator step with its own check: every box and the console run a release at or above the floor's `min_release` before `control/seeds-protocol.json` is written, and a `--from` on a dev test host succeeds afterwards |
| 3 | **The first plan to write.** **Recovery foundation, one slice.** The publication foundation for every non-HA host (the trio and `.env`, sealed, plus the per-host inventory object); sealing for born-HA hosts; host-env fixed mode; `carlos system fence`; a minimal `restore-box` (fixed boxes, same region, the steps above over whatever the box replicates today); the dev rehearsal | platform | medium | **Not started.** Born-HA hosts publish `.env` unsealed (none on flagship); release-key deny live (by hand) |
| 4 | §5.1 replication set: inventories, multi-DB routes, whole-set restore, self-running generator, Litestream on every fixed box; then the IE cutover to 0.5.15 | platform | large | **Not started.** #284 slice A must merge first |
| 5 | §5.2 proof: drills reporting integrity, age and proved staleness, published verdicts, new alert rules, the archive check | platform | medium | **Partly done.** restore-verify armed by hand on IE and passing daily; nothing published, no new rules, lag rule still nil. Includes the embedded proof sync (R6) |
| 6 | §5.3 widened: app files, sibling trees, box-level sets, uncovered reports | platform | medium | **Not started** beyond born-HA hosts (P1a) |
| 7 | §5.5 `carlos ops offsite`: development may start at any time; it is **ready** to replace the interim only after step 3 (sealed `.env`, so no plaintext secret reaches the copy) and step 4 (the `boxes/<ref>/` scheme and inventories it copies). Readiness also requires refusing every object that a files manifest version names through an item for which `pubclass.IsRawSecretItem` holds, with the copier's own test over that predicate's table; until the operator migration has run, every historical raw object is refused (Paul, 2026-10-31). The drill host comes with it, and so do the UK, US and AU destinations: the plan picks each provider and Paul approves it (R3) | platform | large | **Not started.** The interim covers eu-west-1 (step 2a) |
| 8 | `restore-box` widened to the full order; the recovery hold and `recovery release` with their guard tests and simulation; the runbook; the region-loss rehearsal (§8) | platform + carloku | medium | **Not started.** README lists the hand-built state |
| 9 | §5.7 smaller fixes | both | small | **Partly done.** Data-bucket noncurrent lifecycle done 2026-10-25 |

Each platform step goes through the usual spec review, plan, build, Astra
review (three rounds at most), release and roll, dev first. Steps 1 and 2
are carloku ops and can happen now; so can 2b. Step 3 is the first plan to
write: the publication foundation, sealed escrow, host-env fixed mode, the
fence, a minimal `restore-box` and the dev rehearsal. It comes first among
the platform steps because it makes a box recoverable, and proves it,
before coverage widens. Step 9 can land at any time.

## 7. Provider boundary

| Piece | Core (any S3-compatible store) | AWS adapter | Without AWS |
|---|---|---|---|
| Replication, inventories, drills, alerts, files publication, sealed escrow, restore-box | all core | none | same |
| The fence | the operator revokes the old box's storage credentials and records it | deny-all inline policy on the instance role, conditioned on `ec2:SourceInstanceARN`; stop or terminate | the operator's recorded revocation |
| The copier and the drill host | any S3-compatible source and destination, through the store interface | an IAM user: read, plus one PutObject on `control/offsite.json` | a read-only key from the store's provider |
| Box liveness and archive checks from outside | edges files read by the copier | none | same |
| `host.env` escrow | operator-held copy | SSM through `carlos system host-env`, group or fixed mode | the operator's copy |
| DNS export | DNS provider interface | Route53 | the deployment's DNS provider, or none |
| SSM read narrowing, release-key deny | n/a | IAM | n/a |
| EBS snapshots | n/a | carloku tofu only | operator's choice |

Core packages don't import the AWS SDK, enforced by the existing import
test; adapters load through `internal/rootaws`. The offsite destination is
any S3-compatible endpoint. Hetzner is just carloku's choice.

## 8. Region loss

**What this design gives.** A region that is down takes its in-account
copies with it, so recovery comes from the off-account copy, and it is
one-way.

1. **Fence first.** `carlos system fence` puts the deny policy on the IE
   box's role. IAM is global, so it holds while Ireland is down. The deny
   policy stays until an operator retires the old box, so when Ireland
   returns, the old box can't write to anything, and the runbook stops it
   as soon as the region's API answers.
2. **Seed new buckets.** `carlos ops offsite restore --to` writes the
   newest verified versions (§5.5) into a new deployment bucket and a new data
   bucket in another EU region. Bucket names are global and the old ones
   still exist, so the new buckets get new names. No `lock.json` is
   restored.
3. **The platform box.** A replacement box runs `restore-box --from <IE
   ref>` with a new reference: the console, the box registry, unit tenants
   and addr-route services come back from its box-wide inventory. The
   console's and those apps' DNS move to it (Route53 is global and stays
   up). Every other box is repointed at the new deployment bucket through
   host-env and a restart, since every box reads releases and control
   objects from it.
4. **Tenant hosts come back as new hosts** (§3.1 items 4 to 6, 15). Each
   lost-region host returns through the seeded-instance path (f97898f):
   `carlos instances create --app <app> --host <new> --from <old host>
   --recovery` (`createFrom`, `internal/console/apiinstanceseed.go:229`;
   vocabulary in `internal/seeds`). It reads the old host's restored
   replica and mints a new record with a fresh lifetime, and the new host
   takes a fresh lease on its first wake. The owner may later move it to
   another region with an offline move (self-serve offline moves, 953b9fd).

**The recovery hold.** Without a hold, `--from` publishes the seed `ready`
and bumps the serial at once (`apiinstanceseed.go:544`), and ordinary
reconcile mints a row (`internal/provision/seedreconcile.go:108`), so a
request could launch the host and mint a new key before its state is in
place. So:
- **One durable hold, reused from seeds.** `--recovery` publishes the seed
  in a new state, `seeds.StateRecovering`, instead of `ready`. It joins the
  existing pre-ready states (`reserving`, `awaiting-upload`, `uploaded`),
  which `seedAction` (`seedreconcile.go:90`) already maps to `seedSkip`:
  no box mints a registry row for the host. Unlike `reserving` it has no
  janitor deadline. It is in the record, so it survives every restart.
- **One gate: the registry row.** Every launch and every key or token mint
  acts through the host's row on a box: the activator's wake and launch
  path (`ExecBackend` start and seed, from the route lookup), the mint
  paths of HA §7.3 (`prepare.go`, the `backend_exec.go` launch paths,
  `ensureInstanceKey` and `ensureAdminToken`), `EnsureAdminToken` through
  `scheduleToken` (`internal/host/schedule_wiring.go:186`, for timer rows
  the converger makes only for instances the box serves),
  `BackfillInstanceKey(rt registry.Route)` (`internal/activator/instancekey.go:266`)
  and `EnsureClaimAdminToken` (`claim_snapshot.go:61`). The host's
  hostname is new and never held data, so no row for it exists anywhere.
  With no row there is nothing to launch and nothing to mint for. As a
  second check inside the gate, the activator's launch entry refuses a row
  whose seed column reads `recovering`.
- **Proof.** A guard test fails unless `seedAction` returns `seedSkip` for
  `recovering` under every config. A `go/ast` inventory test lists every
  function that can start a process for a host or write its key or token
  (the list above, plus `carlos run`'s picking path), asserts each acts
  only through a registry row, and fails when a new one appears unlisted.
  A seeded simulation runs a held record through reconcile passes on boxes
  of every kind, with requests, schedule ticks, backfill and restarts, and
  fails on any row, launch or `<host>.env` write before release.
- **What is installed while held,** all into the new host's place in the
  bucket, none onto a box: the old host's other inventory members (copied
  into `dbs/<member>/` with a new `dbs.json`), its files publication, its
  sealed `.env` escrow (bound to account and app, so it opens for the new
  host, and present, so the first launch mints nothing), and its private
  store's objects copied into the new host's store.
- **Release.** `carlos system recovery release <host>`, by an operator,
  verifies each piece where it now sits: every inventory member restores
  to scratch with `integrity_check` ok; the files manifest and every
  object it names verify (§5.5's checks); the escrow opens; and the store
  holds every object of the copy's verified listing with matching
  receipts. Only then does it CAS the seed from `recovering` to `ready`.
  Any failure leaves the hold set and names what failed.

**The gaps in step 4, named.**
- **Born-HA hosts can't return as born-HA.** A `--from` create in an HA
  region is stamped HA at birth (`shouldStampHA`,
  `internal/console/seedmove.go`), and how seeding meets HA's first-wake
  rule (an empty baseline, HA §8.4) is not designed; imports into an HA
  region are refused outright (RHA-P1a-C2, `seedmove.go:74`). So the
  replacement region is not an HA region during recovery: a born-HA host
  returns as an ordinary fixed-box host, and is born HA again later through
  N-HA7's operator-run migration slice, which is unbuilt.
- **`--from` stays in its source's region** (its record and the new one
  must name one region). The replacement region therefore runs under the
  lost region's code, with `CARLOS_AWS_REGION` naming where it now is, and
  carloku's region label says so. How a region's data bucket is replaced
  under the hostname history's roster (which names the old bucket) is a
  question the step 8 plan must answer before the rehearsal.
- **The seeds floor is unpublished** on flagship, so the `--from` door is
  shut there today. Paul ruled it published now (R7), as operator step 2b
  with its own check (§6), so the door is open before it is needed.
- **A new hostname.** The hostname history forbids reusing one that held
  data, so every restored host has a new platform hostname, and custom
  domains are re-pointed. Keeping hostnames would need an exception this
  design doesn't add.
- **Rootfs hosts are not recovered by this path** (§3.1 item 18). The
  create door refuses a seeded create for a rootfs app
  (`internal/console/rootfs.go:309`), and record validation refuses a
  rootfs record with a seed (`internal/provision/runtime.go:59`). The
  host's database and file backups still exist in the copy. Recovery is a
  manual redeploy of the app plus a data import, and a rootfs recovery
  path is a later slice.
- **`--from` refuses pooled and fleet sources and restores over 4 GiB.**
  Such hosts are restored by an operator by hand from the copy. The seeded
  path's own open question, whether a seeded host keeps its source's
  instance key, is answered here only for recovery: the restored escrow
  carries the old key.

RPO is the copy's coverage age: under an hour once the verb runs, one to
two hours with the interim. RTO is one working day, operator-run, plus the
per-host restores, rehearsed on dev (§5.6). While Ireland is down, other
regions' boxes keep serving what they already run, but sign-in, deploys
and anything else that needs the console or the deployment bucket stop.
Paul accepted this one-working-day operator restore for region loss until
#251 (R7), with rootfs hosts excluded (§3.1 item 18). For UK, US and AU the
same steps apply once their in-country destinations exist (R3); until then
a region that is down waits for AWS, and a region lost for good loses its
data.

**What it leaves to #251.** Continuous replication of databases, files
manifests and wake state into a second region's bucket, so the loss window
is seconds, not an hour. A promotion step that keeps hosts' identities and
hostnames, with evidence that a region is really gone when reads from it
fail. Automatic fencing at the storage layer, rather than an IAM deny and
an operator. Routing that moves an app's hosts to the second region and
back. Per-app opt-in under the residency rulings, since copying tenant data
to another region is the owner's choice. This design adds no mechanism for
any of it, and conflicts with none: the fence record, the per-box prefixes,
the inventories, the sealed escrows and the checkpointed copy are what a
promotion would fall back on when the second region's replica is behind or
missing.

## 9. Request budget

Steady state, nothing changing, per box per day unless stated.

| Loop | Where | Requests |
|---|---|---|
| Generator, every 10 minutes and on route change | fixed boxes | 0 (local registry and filesystem); 1 inventory PUT per membership change |
| Box-wide replication, `restore-verify` | group boxes | 0: none installed (§5.1) |
| `hibernate-verify` | fixed and group boxes | per tenant host, daily, on one box only (its HRW box on a group box): one restore's GETs (the snapshot and its LTX files) and one LIST of the replica's level 0; per box, about the region's hosts divided by its boxes, times that; 1 PUT for the verdict |
| Box-wide Litestream | fixed boxes | about 50 per idle database: 2 LISTs per hourly L0 retention check, plus a daily snapshot. A changing database adds PUTs while it changes. The plan pins the number with a store-call count before the IE cutover |
| restore-verify | boxes with replicas | per database, one restore's GETs (the snapshot and its LTX files) and one inventory GET, daily; 1 PUT for the verdict |
| Verdict, archive-record and box-secret reads | console, boxes | 0 polling: change-index scopes, inside the existing 30-minute backstop |
| Files publication and `.env` escrow | every host | 0 while unchanged (a local digest decides); 1 PUT per changed file plus 1 manifest PUT per pass that changed; 1 GET before a first mint |
| Fence | once per fenced box | a handful of IAM calls and 1 PUT; 0 steady |
| Copier status read | console box only | 24 GETs (`control/offsite.json`, hourly) |
| Copier, steady baseline | off-box | 0 on any box. On AWS the full scan: 32 a day (one every 45 minutes) of about 3,100 LIST pages at today's 3.1 M objects, so 99,200 LIST pages a day |
| Copier, relists of active prefixes | off-box | an explicit allowance of 20,000 LIST pages a day across the 96 fifteen-minute rounds (about 208 pages a round), most recently changed prefixes first. A round skips any prefix the full scan listed in the previous 15 minutes, so the two never list the same prefix twice in that window. A prefix past the allowance waits for the full scan, which alone meets the 45-minute bound |
| Copier, combined | off-box | ceiling 119,200 LIST pages a day (about $0.60), plus one conditional GET per new or changed object, 96 status PUTs, and receipts kept locally (0). Relists never take the full scan's share. When the full scan alone would need more than 99,200 pages a day to finish every 45 minutes (a current-object corpus over about 3.1 M), the scan period stretches and R8's longer recovery window for newly active prefixes applies, with its alert past 4 hours |
| Drill host | off-box | 0 on any box and on AWS; backup-bucket reads and one status PUT, weekly |
| Recovery hold | per recovered host | 0 steady: the held record mints no row, so no box reads anything for it; release reads what it verifies once |
| Heartbeat URL (optional) | every box | 288 HTTPS pings, 0 S3 |

## 10. Left to the builder

- Package layout, names of internal types, unit file details.
- How a non-HA host notices a changed `.env` or trio, as long as a change
  is escrowed within a minute and before any launch that reads it.
- How the agent triggers regeneration (route-change hook plus timer, or
  timer only), as long as a new database is in the inventory within 10
  minutes.
- The member-name escaping in `dbs/<member>/`.
- The copier's scan schedule, within §9's budget and the 45-minute bound.
- The format of restore's fallback report.
- Exact alert thresholds within the targets in §2.

## 11. Rulings

- **R1 (Paul, 2026-10-23), was question 1:** the off-account copier runs on
  a Hetzner server, pulling from AWS with a read-only identity. Nothing in
  AWS can reach the copy, and no box role widens. Its EU destination is
  Hetzner Object Storage ("we use our Hetzner account").
- **H6 and N-HA5 (Paul, 2026-10-26, region HA):** file durability follows
  the paid plan as a per-app setting; continuous files sync every 10
  seconds, the trio about every second. §5.3 builds on them.
- **R2 (Paul, 2026-10-30):** H6 file publication applies to every host
  (§5.3).
- **R3 (Paul, 2026-10-30):** one off-account destination per jurisdiction.
  The EU goes to Hetzner. UK, US and AU each get an S3-compatible provider
  in that country, chosen now: the step 7 plan picks it, and Paul approves
  the provider (§5.5).
- **R4 (Paul, 2026-10-30):** object lock in compliance mode, 14 days at the
  destination, plus 7 days of in-account point-in-time history (§5.5).
- **R5 (Paul, 2026-10-30):** the copy is sealed to a dedicated offsite
  keypair. The copier holds the public half only; the private half lives in
  1Password and on the drill host (§5.2, §5.5).
- **R6 (Paul, 2026-10-30):** replica freshness is the daily drill plus the
  embedded proof sync, now. The platform replicator is the next thread
  (§5.2).
- **R7 (Paul, 2026-10-30):** a one-working-day operator restore is accepted
  for region loss until #251, with the seeds floor published now. Rootfs
  hosts are excluded, per §3.1 item 18 (§6 step 2b, §8).
- **R8 (Paul, 2026-10-30):** the copier's scan period may stretch as counts
  grow, with an alert when it passes 4 hours (§5.5, §9).

No question is open.

## 12. Astra round 1: dispositions

| # | Finding | Answer in rev 3 |
|---|---|---|
| P1-1 | A stale heartbeat doesn't fence the old box | §5.6: a recorded, enforceable fence (IAM deny on `ec2:SourceInstanceARN`, global; stop or terminate when reachable; manual credential revocation off AWS) before any restore; a distinct reference; group boxes refused; agent and snapshot publisher masked until install ends. §8: the deny stays until the old box is retired. §3.1 items 1 to 3 |
| P1-2 | Copied HA locks strand hosts in a new region | §5.5 never copies `lock.json`; §8 brings each host back as a new host through `--from` (`createFrom`), with a fresh lifetime and lease; born-HA hosts return as ordinary hosts; gaps named. §3.1 items 4 to 6 |
| P1-3 | Multi-database replication under one HA keep proof | §5.1: born-HA hosts stay single-database, the rest reported uncovered (refused); fixed boxes and non-HA hosts get `dbs.json` inventories, `dbs/<member>/` subprefixes and whole-set restore; `ActivatorLeased()` stays the box-wide exclusion. §3.1 item 7 |
| P1-4 | The reused publisher misses sibling trees and files over 64 MiB | §5.3: one inventory rule from `layout/extras.go` for flat and nested; siblings published for non-HA hosts and reported uncovered on born-HA hosts; files over 64 MiB reported uncovered with an alert; "durable" means complete; chunking later. §3.1 items 7 and 8 |
| P1-5 | Daily discovery breaks the one-hour offsite RPO | §5.5: a rotating full scan every 45 minutes plus 15-minute re-lists, about 100,000 LISTs a day (§9); coverage age is what `control/offsite.json` reports; growth is Q8 |
| P1-6 | A completed pass is not a restorable checkpoint | Rev 4 (see round 2): restore-time checks; a pass record is not completeness. §3.1 item 13 |
| P2-7 | host-env gives a fixed box group identity | §5.4: explicit group and fixed modes, a per-box operator scope, the separately restored settings named. §3.1 item 11 |
| P2-8 | Fleet boxes have no registry snapshot | §5.1 always claims the registry; §5.6 restores a fleet box's registry from that replica, in the fleet's own location, by the owner. §3.1 item 14 |
| P2-9 | The change counter misses WAL-only progress | Rev 4 (see round 2): never "current". §3.1 item 12 |
| P2-10 | No scheduled proof of the archive or the copy | §5.2: the archive record and its check from the copier; the weekly drill host with the private key; both alert from outside AWS |
| P2-11 | ETag and size can't be compared across encryption | §5.5: receipts of source and destination identity, kept locally on the copier (0 requests, §9) |
| P2-12 | Q5(a) overstated what a compromised copier can't read | §5.5 and §11 (now R5): the public key can't decrypt the destination; source reads and plaintext handling stay trusted |
| P2-13 | The order puts recovery late | §6: step 3 is one slice of publication foundation, sealed escrow, fence, minimal `restore-box` and the dev rehearsal; coverage widens after; the copier's development is separate from its readiness |

## 13. Astra round 2: dispositions

Stopping rule 2 applied to P1-2, P1-6, P2-9 and P2-10; Paul chose "refuse,
and check at restore".

| # | Finding | Answer in rev 4 |
|---|---|---|
| P1-2 | A new hostname doesn't hold recovery installation closed | §8: `--recovery` publishes the seed `recovering`, a pre-ready state `seedAction` already skips, so no row is minted on any box; every launch and mint path acts only through a row (named); the launch entry also refuses a `recovering` row; guard test, `go/ast` inventory and seeded simulation; state installed in the bucket while held; `recovery release` verifies everything before the CAS to `ready`. §3.1 item 15 |
| P1-6 | App-release dependencies described wrongly | §5.5: the copier tracks no dependencies; restore and `--at` choose the newest version whose transitive set verifies: pointer (`verifyPointer`), manifest (`CheckManifestDigest`), every artifact (`SHA256`, `Size`), rollback targets only where they verify; files manifest (`ValidateManifest`, `checkManifest`) then every object (`fetch`); fallback reported. A pass record is only "a full pass finished at T". §3.1 item 13 |
| P1-14 | Widened file publication exposes rendered secrets | §5.3: one classification in `internal/layout` (app, sealed, regenerated, replicated, never), called for every path before staging; generated config and sidecar environments regenerated, the trio sealed only; table guard test with an exhaustiveness check, and a `go/ast` test that nothing stages app bytes without it. §3.1 item 16 |
| P2-9 | A checkpointed WAL doesn't make counter equality proof | §5.2: the drill reports integrity, replica age and proved staleness only; "current" waits for #290's witness; the repeated-unknown alert stays. §3.1 item 12 |
| P2-10 | The drill host can't write its verdict | §5.2: a separate status bucket the drill host may write; the backup bucket stays read-only to it |
| P2-15 | Group-box replication rules contradict | §5.1: group-box registries are rebuildable and not replicated; no config, Litestream or drill on group boxes; §9 counts 0. §3.1 item 17 |

## 14. Astra round 3 (final): dispositions

Astra R3 final: NOT READY on one P1, refused up front as Astra advised; P2s
fixed; no round 4 (three-round limit). Every round 2 finding was resolved.

| # | Finding | Answer in rev 4.1 |
|---|---|---|
| P1-16 | Rootfs hosts cannot use the specified recovery path | Refused up front: §3.1 item 18 and §8's named gaps. `--from --recovery` does not recover a rootfs host (`internal/console/rootfs.go:309`, `internal/provision/runtime.go:59`); its backups remain in the copy; recovery is a manual redeploy plus data import, a later slice. No rootfs path is designed here |
| P2-17 | Excluding group boxes from drills also excludes their tenant replicas | §5.1 and §5.2: group boxes skip only box-wide replication and `restore-verify`; `hibernate-verify` (`internal/ops/hibernate_verify.go:45`) runs on group boxes too, each host verified only by its HRW box (HA A10); budgeted in §9 |
| P2-18 | The discovery budget leaves relists unbudgeted | §9: a steady baseline of 32 full scans of 3,100 pages (99,200 a day), a separate 20,000-page relist allowance deduplicated against the full scan, a combined ceiling of 119,200, and Q8's longer window when the full scan alone outgrows its share |

