# A daily plain-SQLite copy, made by the restore drill

Status: rev 5, 2026-12-12. Astra round 3 (`ca85be30e`) spent the review
budget. Per Paul's ruling, this revision applies cuts and up-front
refusals; the plan review and the build's diff reviews carry the rest.
Changes from round 3 are marked "(astra R3 Pn)". Rev 4 was b9dfae98d.
Discussion #1663; branch `plain-backup-1663`. Code claims cite file:line
at `ca85be30e`. Plan:
`docs/superpowers/plans/2026-12-12-plain-backup-slice1.md`.

## Summary

- The nightly hibernate-verify drill already restores each hibernating
  instance's replica into a throwaway file, brackets it with an identity
  check, and runs `integrity_check`. After a pass, it now uploads that
  file to `plain/r7/` in the region's data bucket, one copy per instance
  lifetime per UTC day.
- **Slice 1 is narrow.** It covers non-HA hibernating instances, on
  claims-off boxes, in accounts whose plan has `history_days` of 7 or
  more, and only to a data bucket an operator has verified. Everything
  else is refused up front and shown as not covered.
- One lifecycle rule keeps each copy 7 days. Writes are create-only, and
  no principal may delete (R4).
- Restore is `carlos db pull --plain --out`, through a route that never
  reads the replica. A damaged replica can't block recovery of a healthy
  copy.
- **Trade-off.** Copies are made on the drill's daily schedule from the
  replica. The record shows the real time of the last successful copy,
  which can be older than a day when the drill's budget doesn't reach a
  host (astra R3 P3). A copy protects against the replica later becoming
  damaged or undecodable. It does not protect against frames Litestream
  never shipped (#1665 option D).

## 1. What this protects

It protects against:

- damage to the replica after the drill's pass (#1443's class);
- a Litestream or LTX change that stops old replicas decoding;
- loss of the replica prefix or its `head.json`.

It does not protect against:

- commits the replica never received;
- a replica that restores and passes `integrity_check` but holds wrong
  rows.

## 2. Scope and up-front refusals

A slice-1 copy is made only for a host that meets all of these. Each
miss is recorded as a reason. §5 has what each costs.

| Condition | Why |
|---|---|
| The route hibernates, and is not a sidecar | R5 overridden by Paul's cut |
| The judged record: kind `instance`, not `HA`, no `Pool`, no `Demo`, no fleet placement, `Region` is this box's | from one observation (§4.2) |
| **Not HA** (astra R3 P1.5) | the drill assignment can change between two boxes' runs, so two boxes could both upload |
| **The box is claims-off** (it has a lifetime judge, `internal/host/boxjudge.go:21-26`) | a claims-on lifetime is a claim the drill can't observe (astra R3 P1.2) |
| The app has no trash marker (`apps/<a>/<b>/deleted.json`, `internal/release/trash.go:36-38`) | a trashed app's copies must stop at the deletion request (§4.5) |
| The plan decision gives a copy (§4.3) | R1, R2 |
| The box's data bucket has a current operator verdict (§4.4) | R4, retention, offsite (astra R3 P1.3) |
| The file is at most 4 GiB | the `--seed-file` limit; one PUT fits |

**Later slices:** always-on rootfs instances, sidecars, HA instances,
non-sleeping exec instances, claims-on deployments, and `console.db`.
`console.db` would need `VACUUM INTO`, so deleted rows don't survive in
free pages.

## 3. Facts

| Fact | Where |
|---|---|
| The drill restores activator-leased hosts into a per-host scratch directory it removes on return; a pass needs a clean restore, the bracket and staging closed clean, and the replica not proven stale | `internal/ops/hibernate_verify.go:454-582` |
| The restore checks the file, then removes it in a deferred sweep | `internal/lease/check.go:349-384` |
| The drill bracket reads only the record object and drops `RegionChangedAt`, pool and demo | `internal/ops/drillidentity.go:115-143` |
| The lifetime judge: record, then its incarnation slot; a stale body beside a retired slot is not valid | `internal/provision/lifetime_judge.go:45-115`; retirement order `internal/console/lifetimes_retire.go:16-35` |
| `copySince` | `internal/console/verifyaccept.go:39-53` |
| `dbGate` resolves the replica, so `head.json` is read before any handler runs; the stream limit, idle deadline and audit live in the handlers | `internal/console/apidb.go:172-246`, `:509-547` |
| The streamed PUT is create-only | `internal/release/store.go:1308-1325` |
| Every S3 attempt is counted, retries included, by operation and key class | `internal/s3meter/meter.go:1-24` |
| Box roles may put and delete anything in the data bucket, and have no `GetLifecycleConfiguration` | `infra/modules/region-host/main.tf:189-195`; `group_iam.tf:12-25` |
| The remote module's data bucket rule expires noncurrent versions only | `infra/modules/region-remote-host/main.tf:44-55` |
| Operator-only writes by bucket policy (`operator_role_arns`) | `infra/modules/deployment-buckets/main.tf:313-324` |
| A plans pass that fails one account keeps that account's old limits; a failed marker read keeps the last cache | `internal/host/plans_pass.go:76-122` |
| Box files under `<data>/monitor` are listed one by one in the claim census | `internal/host/claimcensus.go:119-126` |
| Drill verdicts merge per host, resetting on a new identity | `internal/dbverify/dbverify.go:249-290` |
| The DPA's deleted-app backup inventory and its verify-then-done action | `2026-11-25-dpa-and-retention-design.md:695-726` |
| An app stays in the trash 30 days before purge | `internal/release/trash.go:34` |
| `--at` today is RFC 3339 only | `db.go:136-150` |

## 4. Design

### 4.1 In the drill

After `drillOne` reaches a pass, and only then:

1. **Keep the checked file.** The restore's sweep gains a mode that leaves
   the checked file in the host's scratch directory, which `drillOne`
   already removes on return. If a `-wal` is left with content, the file
   is not uploaded.
2. **Local refusals** (§2): the switch (§6), route, box mode, plan decision, size.
   No requests. Then the bucket verdict (§4.4): one GET for the whole
   run, made by the first host to get here.
3. **Final check, immediately before the PUT** (§4.2): one judged
   observation of the record and its slot, plus one GET of the app's trash
   marker. That is 3 GETs.
4. **PUT** to the day's key (§4.6), create-only, with a SHA-256 checksum
   and the metadata, under a 10-minute deadline that counts against the
   run's budget. A 412 means today's copy already exists, which is
   success. Nothing retries until tomorrow's drill.

The verdict is unchanged. The plain outcome is its own field (§4.8).

### 4.2 One observation decides lifetime and eligibility (astra R3 P1.2)

The final check uses `LifetimeJudge.Observe` (record, then slot). The
upload goes ahead only if:

- the verdict is `LifetimeValid` and the record isn't retired;
- the identity it gives (account, app, host, region, incarnation) equals
  the bracket's;
- every eligibility field in §2 holds on that same record.

The key's `<since>` is `copySince` computed from that record.
`copySince` moves from the console to `provision` so the drill and the
console share it. Nothing comes from the bracket's projection, which lacks
those fields.

### 4.3 Plan decision (astra R2 P1.4, R3 P2.1)

The agent's plans pass writes `<data>/monitor/plan-copies.json`:

```
{"v":1, "state":"on|off", "state_at":"<last successful marker read>",
 "accounts":{"<sqid>":{"history_days":7, "read_at":"<last successful read>"}}}
```

- A failed read leaves `state_at` or `read_at` as it was, never stamped
  fresh.
- Until the first successful marker read there is no file, which means no
  copy.
- The drill refuses a timestamp more than an hour old or in the future.
- With `on`, the account's `history_days` must be at least 7, compared
  as integers (106,751 can't overflow). With `off`, every in-scope host
  qualifies.
- The file is registered in the claim census.

### 4.4 The bucket verdict (astra R3 P1.3)

Uploads go only to a bucket that has been verified by name:

1. **Probe, box identity.** `carlos ops plain-probe` runs on a box as
   `carlos`, with the box role, against its data bucket:
   - a first conditional PUT succeeds;
   - a second conditional PUT to the same key gets 412;
   - an unconditional PUT gets 403;
   - `DeleteObject`, a version delete and each key of a `DeleteObjects`
     batch get AccessDenied;
   - a GET returns the original bytes.

   It asks the instance's own metadata address for the box's role and signs
   everything with that, whatever the shell holds (Paul, 2026-12-14). It
   writes its result, create-only, to
   `plain/r7/_probes/<ref>-<unix>.json`, which expires like every copy.
2. **Verify, deployment identity.** `carlos ops plain-verify --bucket <name>
   --offsite-excluded "<evidence>"` runs in an operator shell. It reads
   the bucket's lifecycle configuration, versioning, policy and Object
   Lock configuration, and passes only when:
   - current objects under `plain/r7/` expire after exactly 7 days, with
     no overlapping rule shorter;
   - no overlapping rule moves them to `GLACIER` or `DEEP_ARCHIVE`, where a
     restore can't read them straight away;
   - noncurrent versions under `plain/` expire in 7 days or fewer;
   - versioning is on and there is no default Object Lock retention;
   - both `plain/*` denies are present as written (§4.7);
   - the deployment bucket's versioning is on, so the verdict gets a version
     id;
   - a passing probe for this bucket is under 24 hours old;
   - the offsite exclusion is attested.

   It then writes `control/plain-verdicts/<bucket>.json`: bucket, region,
   what it checked, the evidence, the verifier's ARN, `verified_at` and
   `expires_at` (35 days on). A bucket policy lets only
   `operator_role_arns` write or delete that prefix.
3. **Box (redesigned, Paul, 2026-12-13).** The drill reads the verdict on
   its own `CARLOS_HIBERNATE_BUCKET` from the deployment bucket, with one
   GET a run, when the first host has passed every local check. It uploads
   only when the verdict names exactly its bucket and hasn't expired. A
   read that fails means no copies that run. No box keeps a copy, so a
   verdict taken back counts from the next run, and within 45 minutes of
   the read in a longer one. Only the S3 deployment bucket's verdict
   counts, never a directory-backed store's.

No box polls for it: the cost is one GET a day for each switched-on box.
A box switched on against an unverified bucket, a
remote bucket whose rule only expires noncurrent versions, or an expired
verdict uploads nothing and reports `bucket_unverified`. Verdicts are
renewed by re-running step 2 at least monthly; the release recipe gains
that line.

**Before any switch-on (Paul, 2026-12-13).** The reader trusts the verdict
it finds, and until the prefix's deny is in force any box role can write
one. So each switch-on passes a gate first: a box's write to the prefix is
seen refused, the verdicts are then written afresh, and every version
under the prefix is matched to an operator's run. The plan's Task 14 has
the steps. Nothing in the reader checks who wrote a verdict.

### 4.5 Deletion, measured from the request (astra R3 P1.4)

- **Instance delete request.** Retirement's first durable step makes the
  record a tombstone or retires its slot (`lifetimes_retire.go:16-35`),
  and the judged final check then refuses.
- **App delete request.** The trash marker is written at the request;
  the final check reads it and refuses.

Before vs after the final check:

- **A deletion before the final check:** no upload.
- **A deletion after it:** at most one PUT already under way completes,
  within its 10-minute deadline. That copy is the last.

The last copy then becomes current-eligible within 8 days (7, rounded up
to the next UTC midnight) and noncurrent-eligible within 7 more. S3
counts noncurrent expiry from the delete marker it creates at the current
expiry, so the nominal total is 15 days 10 minutes from the request. That
is a schedule and not a bound: S3 acts on eligible objects
asynchronously, and a late delete marker starts the second 7 days late
too. AWS advises against relying on lifecycle alone for a contractual
deadline. So:

- **Inventory.** The DPA's `backup_inventory` row gains the
  `plain/r7/hosts/<host>/` prefix. Its operator action can't delete there
  (R4); it lists every version under the prefix and marks the row `done`
  only when none remain. Rows still holding plain versions 25 days after
  the request alert operators. The break-glass is a reviewed tofu change
  that exempts one temporary role from `PlainCopiesAreNeverDeleted`. That
  role may only list the bucket and delete versions under that host's
  prefix, and goes when the change is reverted.
- **Hold.** A deployment doesn't switch on until the DPA's on-request
  measurement (DPA spec `:720-726`), rerun with plain copies, shows
  verified removal within 30 days of the request.

### 4.6 Key (astra R3 P1.5, P2.3)

```
plain/r7/hosts/<host>/<incarnation>/<since>/<inv-day>.sqlite3
```

- `<since>` is `copySince` in Unix nanoseconds (0 if none).
- `<inv-day>` is 99,999,999 minus the UTC capture date as `YYYYMMDD`, so
  newer days sort first.

One key per lifetime per UTC day, written create-only, means a second run
on the same day stores nothing new (412). There are no ties.

Metadata on the object: the identity, `since`, `captured_at`, the replica
TXID, the SHA-256 and the platform version.

**Selection.** The door computes `<incarnation>/<since>` from the record
it admitted.

- **Newest:** LIST `max-keys=1` under that prefix.
- **`--at <YYYY-MM-DD>`:** the same LIST with `StartAfter` set to the
  prefix plus `<inv-day of the next day>.sqlite3`. That returns the
  newest copy dated on or before the given day.

`--plain` takes its own date parser (UTC calendar date) and refuses an
RFC 3339 time. Ordinary `db pull --at` is unchanged. Older lifetimes sit
under other prefixes and are never returned. At restore, the metadata's
identity and `since` must equal the admitted record's.

### 4.7 Lifecycle, immutability, encryption

- **Lifecycle.** `deployment-buckets` gains a rule expiring current
  objects under `plain/r7/` after 7 days, and a precondition that
  `data_noncurrent_days` is at most 7. Buckets under `region-remote-host`,
  and region data buckets written by hand in a deployment's own root, get
  no verdict until they carry the same rule and denies. Their instances
  get no copies.
- **Immutability (R4).** Two denies on `plain/*` for every principal:
  - `PutObject` without `If-None-Match` where `s3:ObjectCreationOperation`
    is true;
  - `DeleteObject` and `DeleteObjectVersion`.

  No COPY and no multipart are used.
- **The verdict prefix** gets operator-only writes and deletes (§4.4).
- **Encryption (R3).** SSE-S3, the bucket default.

### 4.8 What the record and people see (astra R3 P2.4)

Each drill verdict gains a `plain` field:

- `last_ok_at` and `last_ok_key`;
- `last_attempt_at` and `last_attempt` (`ok`, `exists`, or a reason:
  `off` (switch unset), `scope`, `ha`, `claims`, `trashed`, `plan`, `bucket_unverified`,
  `too_large`, `record_changed`, `put_failed`, `not_safe` (the restored
  file still had a WAL, so it wasn't safe to upload; astra plan R2));
- `failed_days`, consecutive days with `put_failed`.

Rules:

- A day the drill doesn't reach is not an attempt, and doesn't change the
  streak.
- A refusal resets the streak.
- A new identity resets the whole field, as the verdict merge already
  does.

Where it shows:

- **Backups tab and `carlos instances backups`:** a "Daily copy" row
  showing `last_ok_at`, or the latest reason.
- **`hibernate-verify` output and `/fleet/backups`:** per host and per
  region, copies and reasons.
- **Alerts:** `plain_put_failed` at `failed_days` of 2; `plain_behind`
  when a passing, eligible host's `last_ok_at` is more than 2 days old;
  `plain_bucket_unverified` once per box.

### 4.9 Restore (astra R3 P1.1)

`GET /api/cli/apps/{account}/{app}/db/{host}/plain[?at=<date>]` gets its
own handler, with the same people-only `svcrole.Set{}`.

- **Admission.** The person, membership, rate, judged record, class and
  residency checks move out of `dbGate` into one admission step that
  returns the admitted record. `dbGate` and the plain handler both call
  it. The plain handler never resolves the replica or reads `head.json`.
- **Unchanged from the existing downloads:** the per-person stream limit
  (`dbStreams`), the idle watchdog and the `db-read` audit row, written
  before the body streams.
- **Requests:**
  - admission's own reads: the record, its slot with lifetimes on, and
    its claim with claims on;
  - 1 LIST;
  - 1 GET of the object, whose metadata is compared before any byte is
    sent.

The CLI checks the SHA-256, runs `CheckDBContext`, and only then names
the file. Then `carlos instances create --seed-file` starts an instance
from it.

## 5. Budget, counted at the wire (astra R3 P2.2)

Counted with `s3meter`, per attempt, by bucket and key class:

| Per drilled slice-1 host, per day | Deployment bucket | Data bucket `plain/` |
|---|---|---|
| Pass and eligible | 3 GETs (record, slot, trash marker) | 1 PUT (plus any SDK retries) |
| Refused locally, failed, or not reached | 0 | 0 |
| Final check refuses | 3 GETs | 0 |
| Same day again (412) | 3 GETs | 1 PUT |

Each box's run adds one GET of the bucket verdict (§4.4), if any host gets
that far.

At 300 passing hosts that is 900 GETs, one more per box, and 300 PUTs a day: $0.0019 a
day, about $0.06 for a 30-day month at $0.005 per 1,000 PUTs and $0.0004
per 1,000 GETs, before retries.

Storage is a nominal once-daily estimate: about 7 current and 7
noncurrent copies, 14 x S, where S is the slice-1 bytes. That is $0.32 a
month per GB of S. S will be measured on dev and flagship; the durability
figure is not an estimate of it.

A restore costs admission's reads plus 1 LIST and 1 GET.

## 6. Switch-on

Off by default. Per deployment, in order:

1. Apply the module change: rule, precondition, the plain denies and the
   operator-only verdict prefix.
2. Exclude `plain/` from every offsite copy.
3. Run the probe on a box, then the verify step for each bucket (§4.4).
4. The gate (astra plan R2): on a dedicated canary box in that
   deployment, holding only the approved synthetic instance, witness the
   full DPA deletion procedure. It covers the inventory action across
   `instances/`, `moves/` and `plain/`, an injected partial failure, a
   retry, and verified removal of every version within 30 days. The
   canary's switch goes off as soon as its version is confirmed. Record
   the evidence at one gate per deployment, and hold if it misses 30
   days.
5. Set `CARLOS_PLAIN_COPIES=on` in host.env on the general boxes.
6. Witness: a second bucket left unapplied gets zero uploads from a box
   switched on against it.

Dates (R6, revised by the plan's round-2 ruling): everything lands with
uploads off. The canary starts on dev at the 2026-12-21 roll. Targets:
dev switch-on about 2027-01-06, flagship about 2027-01-20. The gate wins
over the dates.

Rollback: a box rolled back to a build from before the `plain` field
republishes its record without it, so the plain history (last copy, streak)
disappears until a current build's drill records it afresh; the copies in
the bucket are untouched (astra Task 1 review, note).

## 7. Rulings and open items

- **R1:** one 7-day rung.
- **R2:** Personal and up.
- **R3:** SSE-S3.
- **R4:** create-only writes plus the denies.
- **R5:** overridden by the cut. Rev 5 also excludes HA and claims-on.
- **R6:** dates unchanged, gated on §6.
- **Open:**
  - Teams has no `history_days`, so it gets no copy.
  - The offsite exclusion is a change to the interim job, outside this
    repository.

## Superseded and review history

Revs 1 to 3 designed a separate copier (stop capture, spool, refresh,
central verdict), at 25715cd15. Rev 4 is the drill cut, at b9dfae98d.
Astra findings:

- `docs/superpowers/reviews/CODEX-FINDINGS-plain-backup-r1-gpt62-astra.md`
  (`c37ea45fb`)
- `-r2-` (`123b6bdd0`)
- `-r3-` (`ca85be30e`)

Round 3 dispositions:

- P1.1: own route; admission shared.
- P1.2: judged observation; claims-on excluded; demo and pool from the
  same record.
- P1.3: per-bucket operator verdict; probe with the box role.
- P1.4: clock from the request; inventory; hold.
- P1.5: HA excluded; day key.
- P2.1 to P2.4 and P3: accepted.

No further spec rounds. The plan review and the diff reviews carry the
rest.
