# Backups owners can see and check

Status: rev 6.1, 2026-11-11 (§2b: Astra round 2 READY AFTER FIXES, its dispatch/completion fix and P3 applied; no round 3). Rev 6: §2b rewritten after its Astra round 1 (NOT READY, all 7 accepted). Rev 5: D8 download job §2b, D9 UX pass and §2 layout. Rev 4.1: D7 recorded. Astra round 3 READY AFTER FIXES; its one fix (§9's backstop GETs) applied in rev 3.1. Fable 5.2's guidance (PROCEED WITH CHANGES, `FABLE-GUIDANCE-member-backups.md`) applied in rev 4, marked **(F-N)** (§17). Rev 4 changes product text and slicing, not the reviewed mechanisms. Paul's rulings D1-D5 (§11). Astra round 1
(`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-member-backups.md`)
was NOT READY with 3 P1s and 11 P2s; all 14 accepted (§14). Round 2
(`CODEX-FINDINGS-member-backups-R2.md`) was NOT READY with one new P1, two
new P2s and three round 1 fixes judged partial; all accepted (§15), taking
Astra's recommended choice for the two repeat families. Findings are marked
**(R1-N)** or **(R2-N)** where they changed the text. Round 3 is the last.
Discussion #898; branch `design-member-backups`. Builds on the durability
design (`2026-10-23-durability-design.md`, rev 4.2, called "durability"
below) and absorbs #893. #894 (an owner restoring a live instance in
place) stays its own design.

## Why

Paul, 2026-11-11: "How do we give members/owners/operators confidence that
their data is being backed up and that it's available in the event of a
disaster? Should we also offer very easy offsite / nightly backups?"

Durability is written for operators. Its drills, alerts and runbooks make
the platform recoverable, and nothing in it tells an owner anything. An
owner today can't see whether their instance is copied, how far back it
reaches, or whether anyone has ever restored it.

Two different fears need two different answers:

1. **"Is my data safe if a box or a region dies?"** The answer is evidence
   from the platform's own copies and drills, shown to the people whose
   data it is.
2. **"What if I lose the service itself?"** No copy inside the platform
   answers this, however good it is. Only a copy in the owner's own hands
   does, in a format they can open without CARLOS.

Confidence comes from things people can check, not from a promise. Every
line this design shows is backed by a record the platform wrote, about
that instance, with its time. Where no record exists, the line says
"not shown". Where we know there is no copy, the line says so plainly
(F-1): a soft "not shown" over a known gap would mislead the owner who
later loses data.

## Where things stand (2026-11-11, main 01d6ca78)

- **Databases of sleeping instances** replicate continuously, awake or
  asleep, to `<CARLOS_HIBERNATE_PREFIX>/<host>/` in the region's data
  bucket (`internal/activator/activator.go:167`,
  `internal/lease/lease.go:98-106`). Snapshots are daily and kept 7 days
  (`lease.go:93-95`); pruning runs only while awake (`:70-78`).
- **Other databases** (instances that don't sleep, unit-backed, pooled,
  fleet-placed, served from their own address) are covered, if at all, by
  box-wide Litestream under hand-chosen prefixes, on IE only (durability
  §4.2, §4.4). `carlos db` refuses them (`internal/dbreads/class.go:14-25`,
  `internal/console/apidb.go:54-72`).
- **`carlos db pull --at`** restores on the member's own machine. The
  console reads LTX files with its own role and passes the bytes through,
  and by design never holds a restored database (`apidb.go:1-5`,
  `db.go:4-10`, `internal/dbdoor/restore.go:136-215`). Any account member
  may run it (`dbGate`, `apidb.go:110-176`); service credentials may not.
  Another region's instance is read through a box in that region
  (`apidbforward.go`), people only.
- **Position without a restore:** `dbdoor.PlanRestore`
  (`internal/dbdoor/plan.go:44`) lists all ten Litestream levels
  (`coords.go:24`, `plan_from.go:30`) and reads one header. Where history
  starts is worked out only inside a failed `--at` restore
  (`restore.go:183`, `:259-293`).
- **Drills.** `hibernate-verify` (`internal/ops/ops.go:260-358`) restores
  up to 25 sleeping hosts per run, sequentially, oldest verdict first, and
  publishes `control/restore-verify.json` once at the end
  (`internal/dbverify/dbverify.go:29`, `ops.go:337`). It is one key for
  the whole deployment, and each box's `Publish` replaces the object
  (`:167`), so boxes erase each other's verdicts. Move landing removes a
  host's entry because the verdict described the source copy
  (`internal/host/movespass.go:576`, `movesinstall.go:905`). Both drill
  timers are inert by default (`internal/host/bootstrap.go:183-186`). The
  console doesn't read the record.
- **App files** are published only for born-HA hosts
  (`internal/activator/hafiles.go:22-36`). The files manifest has no
  completed-snapshot time (`internal/hostfiles/manifest.go:64`).
- **Off-account copy:** the interim rclone job copies eu-west-1 buckets
  to Hetzner. `control/offsite.json` is spec only, and durability §5.5
  says a finished pass proves nothing about any one object.

## Goals

1. An owner or member can see, for each instance, how recent its copy is,
   how far back it reaches, and when a restore of it was last tested and
   with what result.
2. An owner can get a copy into their own hands now, and every night
   without thinking about it, in a format that opens without CARLOS.
3. An operator can see the same evidence for the whole fleet in one place,
   and is alerted when it goes bad.
4. Nothing shown claims more than a record about that instance proves.

## Non-goals

- Restoring a live instance in place (#894).
- (Rev 5: a browser download is now in scope, §2b, without the console
  ever holding a restored database.)
- The operator-side durability work itself (inventories, offsite copier,
  restore-box). This design builds only the drill-verdict piece (§3),
  because the panel needs it first.
- A public status or trust page. §6 records the intent.

## Anti-goals

- **A green tick, "backed up", or "up to date" anywhere.** A drill never
  proves a replica is current (durability §3.1 item 12, #290).
- **Regional or deployment progress shown as an instance's coverage**
  (R1-14).
- **The console holding a restored database or an owner's plaintext
  credential.**
- **A new per-box poll, or a console loop that lists replicas.**
- **Requiring AWS for any of it.**

## Refused up front

1. **Claiming the export can't be erased.** The export never lists,
   deletes or overwrites, but an uploader that is compromised could, if
   its key allows it. Versioning alone doesn't stop that: versions can be
   deleted (`internal/lease/versioned.go:261`). Copies are protected only
   by retention the owner enforces and the uploader's key cannot bypass,
   such as compliance-mode object lock, and the docs say exactly that
   (R1-1, round 2).
2. **A destination that doesn't honour create-only writes.** The CLI tests
   `If-None-Match: *` at setup and refuses the destination if a second
   create-only PUT to the same key succeeds (R1-1).
3. **A destination at an internal address**, a plain-HTTP endpoint, or one
   that redirects (R1-3).
4. **Exporting a copy that failed its integrity check.** Nothing is
   uploaded.
5. **An export that wakes an instance.** It reads the replica.
6. **Instances the console can't read a replica for** (`ClassRefusal`,
   `resolveReplica`: doesn't sleep, pooled, fleet-placed, unit-backed).
   The export refuses them. The panel says what is known (F-1): for an
   instance that doesn't sleep, served from its own address, or not an
   instance, the platform keeps no copy of its database
   (`internal/dbreads/class.go:20-21`), so the panel says "we don't keep a
   copy of this database yet". Pooled and fleet-placed instances, whose
   copies exist but aren't readable here, say "not shown".
7. **Other regions' instances in slice 1.** The forwarding path carries
   database contents and admits people only, so it is not reused for
   metadata (R1-11). The panel says "not shown here yet" and names the
   region, and **still shows the "get a copy" command**, because
   `db pull` forwards those instances today (F-2). A metadata-only
   forward is follow-up F1.
8. **App files and the off-account copy in the owner panel, in this
   design.** Neither has per-instance evidence today (R1-4, R1-14). Both
   come back when durability publishes a completed-snapshot time per host
   (step 6) and per-host copy evidence (step 7). Until then the files
   line says files on disk **aren't copied** for every host that isn't
   born HA, which is a known gap (durability §4.4), and "not shown" for
   born-HA hosts (F-1). The off-account copy appears only as regional
   progress in the operator view.

## Design

### 1. The backups door (absorbs #893)

`GET /api/cli/apps/{account}/{app}/instances/{host}/backups`

Admitted for any account member (person), and for service credentials
with the `deploy`, `operate` or `admin` role. It returns a fixed schema
with no database contents, so #893's case (release automation recording a
restore point) is covered. `db query` and `db pull` gates are unchanged.

```json
{
  "class": "replicated",                 // "not_shown" + "reason", or "no_database"
  "copied_to": {"transaction": 48213, "written_at": "2026-11-11T14:02:07Z"},
  "history_from": "2026-11-04T09:10:01Z",
  "last_test": {"result": "passed", "at": "...", "copy_written_at": "..."},
  "export": { ... }                      // §5, present when configured
}
```

- **`class`** comes from one function over the instance's intrinsic
  refusals (`ClassRefusal`, and `resolveReplica`'s pool and fleet
  checks), shared with `db pull` and the export, so the three never
  disagree about what kind of instance it is. **Region availability stays
  per operation (R2-2):** this door answers another region's instance
  with `not_shown`, `reason: "other_region"`, while `db pull` and
  `db query` keep forwarding it exactly as today (`apidb.go:144`,
  `apidbforward.go:145`).
- **`copied_to`** is `PlanRestore(ctx, c, 0)`: the newest TXID and the
  header time of the newest LTX file, the transaction `db pull` would
  restore to. It is not a claim the replica is current. Because no record
  says when an instance last slept or ran, the panel words it as the last
  change saved, not as a check time, so an instance asleep for three
  weeks doesn't read as three weeks stale (F-3).
- **`history_from`** is the earliest `--at` that would succeed, computed
  by the same boundary rules `restore.go` applies (`:183` rounds to the
  next whole second; `:281` admits a transaction-1 file before any
  snapshot). One function serves both, so the door and the restore can't
  drift (R1-7). Absent when it can't be decided.
- **Bounds (R1-13):** one miss lists all ten levels, page by page. The
  planner runs under a 10-second deadline and a cap on files listed;
  concurrent misses for one host share one plan (singleflight); results
  are cached per host for 5 minutes. Past either bound the door answers
  `not_shown`, `reason: "too_large_to_plan"`.

### 2. The Backups tab and the CLI

- A **Backups** tab on the instance page (`AppLinks`, `mobilenav.go:60-80`;
  `templates/app_instance.html`), for owners and members. "Protection"
  stays the edge guard's.
- `carlos instances backups --app shop [--instance <host>]` prints the
  same lines; `--json` prints the door's body.
- **Get a copy:** the tab shows `carlos db pull --app shop --instance
  <host>` ready to copy, plus an `--at` example inside the history.
- One line per field, each with its time. Draft copy in §8.
- **Layout (rev 5, Paul's UX pass, 2026-11-11):** a section head
  "Backups" with **Download a copy** as its one primary action (slice 1b);
  three stat tiles (last change saved, go back as far as, restore test);
  a two-row "What we keep" table (Database, Files on disk) with a chip
  each (Copied, Not copied, Not shown here); one short line under the
  table only when a row needs a reason; the CLI commands inside a "Use
  the command line" disclosure. Every instance shows the same shape, so
  a gap is visible at a glance. Mockup:
  `mb-copy/copy-review/preview/index.html` on branch member-backups-1
  (untracked review folder); approved copy replaces §8's drafts.

### 2b. Download a copy (slice 1b; Paul, 2026-11-11)

Paul: "Is there a case for offering a download via the web console? This
would be via a background job that would have a 'preparing' state and I
guess sent a zip file?" Yes: the CLI command only helps people with a
terminal, and holding the file is the strongest proof the copy exists.
Rev 6 applies Astra's §2b round 1 (`CODEX-FINDINGS-member-backups-2b.md`,
NOT READY, 2 P1 + 5 P2, all accepted, marked **(D-N)**).

**Refused up front in 1b:** instances in another region (the console can
sign only for its own region's bucket, D-1; the CLI command stays);
fleet-placed and pooled instances (as `db pull`); classes with no copy;
deployments with host claims on, `dbreads` disabled, or workers older
than the new operation (D-3); and any deployment whose download
requirements below aren't verified (D-4, D-7). In each case the section
shows the reason and the CLI command, never an enabled Download button.

- **The job is a durable record (D-2, D-5).** The console stores it in
  `console.db`: job id (random), account, app, host, region, the
  instance's incarnation, who started it, state, `expires_at`, the
  object key (derived server-side from the job id, never from browser
  input), size, and a failure reason. One open job per instance, by an
  atomic unique key; a second start returns the existing job. States:
  `queued`, `preparing`, `ready`, `failed`, `expired`. A job not picked
  up, or whose owner misses its deadline (20 minutes), fails; there is no
  automatic takeover, and a fresh press starts a new job. `ready` is
  written only after the upload is confirmed; a late completion from an
  obsolete attempt is refused. Records are kept 7 days, then deleted.
- **Who (D-2).** Start (POST), status (GET) and link issuance (POST) are
  person-only, session plus CSRF, admitted for current members of the
  job's account; service credentials are refused. Every request checks
  the route's account/app/host against the job's binding and the
  instance's current identity (a deleted or recreated instance makes the
  job unusable). Unauthorised and not-found answer the same.
- **Dispatch and completion (D-5, round 2).** The job rides the existing
  `dbreads` protocol rather than a new channel. Starting a job writes the
  `console.db` record first (the dispatch intent), then publishes a signed
  request, `db-reads/<id>/request.json`, with a queue entry under
  `db-reads/queue/<region>/<hour>/` (`internal/dbreads/ids.go:78`,
  `envelope.go:17`), carrying the job's binding and an attempt id. Boxes
  find it by the queue listing they already do (`agent.go:360`); the
  existing per-request election makes one box the owner. The owner writes
  `db-reads/<id>/result.json` (`result.go:41`) when the upload is confirmed
  or the job fails. The console reconciles: on every status request for an
  open job, and in a startup sweep of open jobs, it reads that job's
  result object (a known key, no listing) and moves the record to `ready`
  or `failed`; a result whose attempt id isn't the record's is refused.
  No takeover: a job with no result by its deadline fails. Witnesses: the
  console restarting mid-job, the browser disconnecting, a missed
  notification, and an owner box dying each end in a terminal state.
- **Build (D-3).** The owner's `dbreads` worker gets a new operation,
  `export`, advertised as a capability: it runs `RestoreLocal` (which
  already runs the integrity check, `dbdoor/plan_from.go:146`), then check
  B, then streams the validated database plus `manifest.json` (TXID,
  header time, SHA-256, platform version, `"files": "not_included"`) over
  its existing socket. The worker keeps no network and no credentials; the
  trusted agent zips the stream and uploads it to
  `downloads/<job-id>.zip` in its own region's data bucket.
- **Caps (D-6).** Input, restored and archive bytes each capped (the
  archive is streamed, so no third scratch file); the planner's file cap
  (§1); 20 minutes per job; no retries; at most 2 open jobs per account
  and 10 starts per instance per day; worker slots shared with CLI reads
  and the nightly export. Over a cap: `failed` with the reason, and the
  CLI pointer.
- **Expiry (D-4).** `expires_at` is 24 hours after `ready`; after it the
  console issues no link and the job shows `expired`. Physical deletion is
  asynchronous: a lifecycle rule on `downloads/` (current versions after 1
  day, noncurrent versions and delete markers after 1 day, incomplete
  multipart uploads after 1 day) is added to both AWS data-bucket modules
  and to the MinIO setup contract. Downloads stay off until the
  deployment reports the rule verified.
- **Fetch (D-7).** Pressing the ready button POSTs for a link. The
  console presigns only that job's exact GET, with
  `response-content-disposition=attachment`, valid for the lesser of 15
  minutes and the time left before `expires_at`, and returns it in a
  `Cache-Control: no-store` response that the page follows with
  `Referrer-Policy: no-referrer`. Signed URLs never appear in logs, audit
  details, stored job state, analytics or email. The audit records the
  issuance (`db-download-link`), not a completed download. A link is a
  bearer capability for its lifetime and isn't revoked by a membership
  change; the docs say so. Downloads need the storage endpoint to be
  HTTPS and reachable by browsers, checked when the feature is enabled;
  otherwise the section shows the CLI command.
- **States on the page:** none (Download a copy), preparing (button
  disabled; "usually a minute or two"; the page polls the job's status
  at a bounded rate and stops at a terminal state), ready (Download
  <file> (<size>), until `expires_at`), failed (the reason, button back),
  expired (button back).
- **Shares with 3b.** The nightly export uses the same `export` worker
  operation, with the owner's bucket as the destination.
- **Review.** Round 2 (`CODEX-FINDINGS-member-backups-2b-R2.md`) READY AFTER FIXES; its two fixes are applied in rev 6.1. Ready for a plan.

### 3. Restore tests published per box (durability §5.2's tenant half)

Built here because the panel needs it first. Durability §5.2's text is
updated to point here.

- **The record.** `hibernate-verify` publishes `control/verify/<ref>.json`,
  one object per box, replacing that box's whole contribution each time.
  The single `control/restore-verify.json` stops being written. Move
  landing's `RemoveVerifyEntry` (`movespass.go:576`) moves to the box's own
  record (R1-5).
- **The identity bracket (R1-5, R2-1).** Every drill and export read is
  bracketed by the check `db` reads already use (`internal/dbreads/agent.go:209`,
  `read.go:141`): before planning, the record is read fresh and the
  instance's identity captured (incarnation from `provision.Incarnation`,
  account, app, host, region, not pooled, not fleet-placed, not moving);
  after the last replica byte, the same check runs again and must give
  the same identity. On any difference the restored file is discarded,
  the verdict is `unverified` (`record_changed` or `moving`), and an
  export sends nothing. This is one shared function, not a copy.
- **Each verdict carries that identity:** incarnation, account, app, host,
  region, replica prefix, the time the bracket opened, the restored TXID
  and header time, size, the result (`passed`, `failed`, `unverified`
  with a reason), and when it finished.
- **The console shows a verdict only if** its identity equals the
  instance's current identity and its bracket opened after the
  instance's `copy_since`. The console stamps `copy_since` whenever a new
  copy of an existing incarnation starts: restore (#658), move landing,
  and a region change (a recreate is a new incarnation). The builder
  enumerates every such path, with a test that fails when a new one
  appears. Existing instances are stamped at the release that ships this.
  A verdict from a box that has left the roster for 7 days is dropped.
- **Freshness (R1-6).** The drill reports restore integrity and the copy's
  age. It compares change counters only when the box proves it holds the
  live database (the instance's lease names this box). Otherwise freshness
  is unknown. `stale` appears only when proved; "current" never does.
- **Which box tests which host:** on a fixed box, the box whose registry
  holds it; on group boxes, its HRW box over serving(region), as
  durability §5.2 says.
- **A coverage target (F-5).** Every replicated host gets a verdict at
  least every 7 days. The time budget is the starting point; the
  operator view shows the oldest verdict's age, and operators are alerted
  when it passes 7 days, which is the signal to raise the budget or add
  capacity.
- **The run (R1-8, R2-3).** Drills run first, oldest first, inside a
  45-minute time budget, **over hosts not exporting tonight, plus any
  host whose export was deferred last night**, drilled first (F-8). Exports
  (§5) then run inside their own capacity, and each export is its host's
  drill: one restore, one verdict. An exporting host whose export is
  deferred gets no verdict that night, and is drilled first the next
  night; the deferral alerts operators. The record is published every 10
  minutes and at the end, so an interrupted run keeps what it finished.
  Hosts the budget didn't reach are counted in the record.
- **Arming (D4, Paul 2026-11-11).** `hibernate-verify` leaves the inert
  list on every box that holds sleeping hosts.
- **Reading it (R1-12).** Each box's record is its own change-index scope,
  `control/verify/<ref>` (a new `ChangeScope` arm). At start the console
  lists `control/verify/` once and reads each record. After that it reads
  a record when that box's scope generation moves, through a `ReadGate`
  (`internal/release/changewatch.go:216`) whose maximum age is 6 hours,
  so every known record is also re-read with a conditional GET at least
  every 6 hours whatever its generation says (R1-12, round 2). The same
  6-hour pass lists the prefix to find new boxes' records and drop
  deleted ones.
- **Alerts (operator):** a failed verdict at once, and an `unverified` one
  (other than the time budget) three runs in a row. Both go through the
  existing alert engine.

### 4. The operator view

`/fleet/backups`, behind `operatorOnly`, with the same JSON for system
operators (`apiSystemOperator`). For each region it shows:

- instances by class, with "not shown" broken down by reason
- verdicts: passed in the last 7 days, failed, never tested, the oldest
  verdict's age, and hosts the budget didn't reach
- boxes whose drill is inert or hasn't published in 36 hours
- the off-account copy's last finished pass for the region, labelled as
  regional progress, or "no record"
- exports: configured, finished last night, failing, deferred

It reads only what §1, §3 and §5 already hold.

### 5. A nightly copy to the owner's own bucket

**Setting it up** (owner only; D3):

```
carlos backups export set --app shop \
  --endpoint https://s3.example.com --bucket my-backups --region auto \
  [--prefix carlos/] [--age-recipient age1...]
```

The key ID and secret come from a prompt or stdin, never argv.

- **The CLI tests the destination first.** It holds the plaintext, so it
  writes `<prefix>.carlos-export-check/<random>` with `If-None-Match: *`,
  then tries again with the same key and expects a 412. Any failure shows
  the provider's own error; a second write that succeeds refuses the
  destination (refusal 2). The check objects stay, because the export
  never deletes.
- **Its own envelope (R1-2).** The CLI seals the credential to the
  deployment's public key in a new envelope version whose associated data
  binds a purpose string (`export-credential`), the account, the app, the
  endpoint, bucket, region, prefix and age recipient. App-secret readers
  (`materialize.go:50`) refuse that version, and the export opener refuses
  every app-secret version. A test seals each kind and proves the other
  reader refuses it. Changing any destination field needs a fresh seal.
- **The console's trust (R1-2).** The console decides who may set an
  export (the owner check) and stores the envelope. Because the public
  key is public, a compromised console could point an app's export at its
  own bucket. It can already read every replica, so this adds no reach
  over data. It does add a quiet channel, so every `set`, change and `off`
  emails every owner of the account, and the panel shows the destination
  to every member. On the box, the envelope's bound account and app must
  equal the identity the bracket captured (§3), at both checks.
- **Per app.** Every exportable instance of the app is exported.
  `carlos backups export show|off --app shop`.
- **Plan (D1).** A new `Limits` field, `OwnerExport bool`
  (`internal/plans/catalog.go`), true for Personal and up, checked with
  `EffectiveLimits` (`planlimits.go:136`) at set time and on the box at
  each run. On a downgrade the export stops, the config is kept, and the
  panel says why.

**The destination client (R1-3).** It is a separate S3 client built only
from the owner's sealed fields. It never applies `s3compat.Options()`,
whose endpoint is process-wide (`s3compat.go:66`); quirks are chosen by
the destination host explicitly. HTTPS only. Redirects are refused, and
proxy environment variables are ignored. Its dialer resolves the name and
refuses, on every connection, any address in the classes `egressaddr`
refuses for every tenant (loopback, unspecified, link-local, metadata,
multicast, reserved, NAT64) and in the instance fence
(`egressaddr.FenceDeny`), which covers private ranges. So DNS changes made
after setup are caught at connect time. A self-hoster who wants a LAN
destination is refused in this design (follow-up F2).

**Running it (D5: one nightly window).** The export runs on the box that
tests the host, after that night's drills, which skip exporting hosts
(§3). **Each export is also that host's restore test for the night**: one
restore serves both, and the verdict says so.

1. Open the identity bracket (§3, R2-1). Then plan with `PlanRestore` and
   **pin that TXID**; the restore targets it, not "latest" (R1-9).
2. Reserve the plan's input bytes plus its restored size, plus a floor of
   5 GiB or 10% of the disk, whichever is larger, on the box's data disk
   (never a RAM-backed `/tmp`). If that isn't free, the host is
   `deferred` and operators are alerted. Byte limits are enforced during
   download and restore, following `dbreads/read.go:189` (R1-9).
3. Restore, then close the bracket: the second identity check runs after
   the last replica byte and before any byte goes to the destination. If
   it fails, the file is discarded and nothing is sent. Then
   `integrity_check`; on failure, upload nothing; the verdict is
   `restore_failed`, which alerts operators.
4. Upload, create-only, to a fresh attempt directory
   `<prefix><app>/<host>/<YYYY-MM-DD>/<attempt>/`, where `<attempt>` is
   the start time plus a random suffix: first `db.sqlite3` (`.age` when a
   recipient is set), then `manifest.json` last (R1-10). The manifest
   holds the TXID, header time, plaintext SHA-256 and size, platform
   version, and `"files": "not_included"`. **An attempt without a
   manifest is incomplete**; the docs say so. A retry, or a PUT whose
   outcome is unknown, always starts a new attempt. The export never
   reads the destination.
5. **Bounds (R1-8):** each export has a 30-minute deadline and at most
   one retry. A box gives exports at most 3 hours a night. A host that
   doesn't fit is `deferred` with the reason, and operators are alerted,
   because that is a capacity problem.

**Verdicts and alerts.** The export's result goes in the same per-box
record as §3, under `export`, with the same binding: result, time, the
attempt directory, the TXID, and an error class (`credentials_refused`,
`bucket_missing`, `unreachable`, `address_refused`, `too_large`,
`restore_failed`, `deferred`). The owners are emailed (`s.deliver`,
`delivery.go:41`) and the owner's alert connectors fire **whenever the
newest complete copy is more than 2 days old, whatever the cause**:
failures, deferrals, a plan downgrade or a refused instance (F-8).
`restore_failed` and `deferred` are ours, so they also alert operators.

**What the copy holds is said everywhere, not only in the manifest
(F-8):** the panel line, the setup output and the setup email say "the
database only; files on disk aren't included yet".

**Owners can test their own copy (F-8).** `carlos backups export verify
--app shop` runs on the owner's machine with their own credentials:
it finds the newest attempt with a manifest, fetches it, checks the
SHA-256, decrypts with `age` if needed, and opens it with SQLite. Setup
ends by suggesting it, and warns that a lost age key makes the copies
unreadable.

**Retention is the owner's.** Their bucket's lifecycle rules and object
lock decide what stays (refusal 1). The docs give a recipe.

**Encryption (D2).** Optional, to an age recipient only the owner holds,
so owners decrypt with the standard `age` tool. Adds `filippo.io/age` to
`go.mod`.

### 5a. A pull credential (ruling D7: yes, slice 3a)

`dbGate` refuses every service credential today, deliberately (contents
stay person-only). Fable's proposal (F-6): a narrow role, owner-minted,
scoped to one app, that may run `db pull` only (never `db query`), with
every pull audited. An owner's own cron job or CI then takes a nightly
copy to anywhere, on every plan, with no credential custody on our side
and no outbound path from boxes. The cost: a leaked token reads the
whole database. It is easy for developers, not for everyone, so it sits
beside the managed export (3b), not instead of it.

### 6. Public targets (later)

Once durability steps 5 and 7 are live, a docs page states durability
§2's RPO/RTO table and each region's coverage, generated from §4's data.
Not in this design's slices.

### 7. Order

| Slice | What | Needs | Size |
|---|---|---|---|
| 1 | §1 door (with #893), §2 tab and CLI, the "get a copy" command; the test line reads "not shown yet" | nothing | small |
| 1b | §2b download job (durable job, export worker operation, 24-hour hold with lifecycle rule, presigned fetch, own region only) | slice 1, §2b review rounds | medium-large |
| 2a | §3 per-box records, the identity bracket, arming, the coverage target, operator alerts. Fixes today's fault where boxes erase each other's verdicts (F-4) | nothing | small-medium |
| 2b | §3 `copy_since` and the console reader, the test line, §4 operator view | 2a | medium |
| 3a | a narrow pull credential (§5a; D7) | nothing | small |
| 3b | §5 managed export, database only; envelope; destination client; plan field; owner alerts; `export verify` | 2b, the provider probe | medium |
| later | F1 other-region metadata forward; files and off-account lines once durability steps 6-7 publish per-host evidence; files in the export; F2 LAN destinations; browser download; §6 | durability | |

Each slice goes through plan, build, Astra review (three rounds at most),
release and roll, dev first.

**Slice 1 is not announced as "backups".** It adds checkable facts and
#893, but the restore-test line (2b) is what builds confidence (F-2).

**Before 3b's plan: the provider probe (F-7).** Refusal 2 turns away a
destination that ignores `If-None-Match: *`. Run the CLI's check against
the destinations owners are most likely to use (AWS S3, Cloudflare R2,
Backblaze B2, Hetzner Object Storage, Wasabi, MinIO). If a popular one
fails, bring it to Paul before building, since "very easy" would fail at
setup.

## 8. Draft copy (all through copy review before any build)

Panel lines (times in the viewer's zone):

- "Last change saved: 14:02 today." (F-3)
- "You can go back as far as 4 Nov, 09:10. A restore uses the newest saved
  point at or before the time you pick."
- "We keep about 7 days of history. For anything older, use a copy of
  your own." (F-8)
- "Last restore test passed on 11 Nov at 03:12, using the copy up to 02:58."
- "Last restore test failed on 11 Nov at 03:12. We've been alerted."
  (The second sentence only on a deployment with alert delivery
  configured; otherwise it is left out. F-8)
- "Restore tests aren't shown here yet."
- "Files this app keeps on disk aren't copied yet. Only the database is."
  (born-HA hosts: "Copies of files on disk aren't shown here yet.")
- "This instance doesn't sleep, and we don't keep a copy of its database
  yet." (F-1)
- "Backups for instances in London aren't shown here yet."
- "Get a copy on your own computer:" followed by the command.

Export:

- "Every night we copy this app's databases to my-backups at s3.example.com."
- "Last copy to your bucket: 11 Nov at 03:20, up to 02:58. Database
  only; files on disk aren't included yet."
- "Your newest copy is 3 days old." (email, whatever the cause)
- "The last two copies to your bucket failed: the bucket refused our key."
- "Your plan doesn't include copies to your own bucket. Your settings are
  kept if you change plans."
- Email: "The nightly copy of shop now goes to my-backups at
  s3.example.com. It was set by <person> at 16:40."
- CLI refusal: "This bucket let us overwrite a file we asked it not to.
  Copies there could be replaced, so we won't use it."

## 9. Request budget

- **Door:** on request only. A cache miss is ten level LISTs (more if a
  level spans pages) plus one or two ranged GETs, bounded by §1's deadline
  and file cap; hits are free for 5 minutes. At S3 list pricing that is
  about $0.00005 a miss.
- **Verdicts:** one PUT per box every 10 minutes during the nightly run,
  plus its change-index bump. The console: one LIST and N GETs at start,
  one conditional GET per changed box, and every 6 hours one LIST plus up
  to N conditional GETs, where N is the number of known box records
  (R1-12, round 3). With 30 boxes that is about 124 requests a day.
- **Export:** for exporting hosts the restore replaces the drill's, so
  the drill's cost moves rather than grows. A restore lists the levels and
  GETs the planned LTX files, tens of requests per host. At 1,000
  exporting instances that is about 50,000 GETs a night, around $0.02.
  Writes go to the owner's bucket and cost us nothing.
- **Box CPU and disk:** bounded by §5's reservation, deadlines and the
  3-hour nightly capacity.

## 10. Provider boundary

Everything is core. The owner's destination is any S3-compatible store
through the destination client (§5), which is separate from the
deployment's own store client. Email goes through `s.deliver` (Keymail
first; SES is its existing AWS adapter). A deployment with no AWS loses
nothing in this design.

## 11. Rulings (Paul, 2026-11-11)

- **D1.** The panel and `db pull` on every plan; the nightly export for
  Personal and up.
- **D2.** An optional age recipient; `filippo.io/age` added.
- **D3.** Members see the panel and can pull, as today. Only owners set up
  or stop the export. (Recommended; not separately asked.)
- **D4.** `hibernate-verify` armed by default wherever sleeping hosts
  live, with a time budget instead of the 25 cap.
- **D5.** One nightly window per region; owners don't pick the hour.
- **D6.** #893 absorbed into slice 1's door. (Recommended; not separately
  asked.)
- **D7.** Yes: the narrow pull credential (§5a) ships as slice 3a, before
  the managed export. It is new authority over database contents, so its
  plan gets Fable as a second reviewer beside Astra.
- **D8.** A console download of a copy, as a background job with a
  preparing state and a zip (§2b, slice 1b). Paul asked for it, 2026-11-11.
- **D9.** Every UI change gets a UX pass before copy review (AGENTS.md,
  Paul 2026-11-11); §2's layout is the result for this section.

## 12. Test plan (for the builder)

- **One classification function**, walked by a table test over every
  intrinsic refusal reason; the door, `db pull` and the export share it.
  A test proves another region's instance is `not_shown` at the door and
  still forwarded by `db pull` (R2-2).
- **The identity bracket.** Deletion, recreation in the same and another
  account, and a move, each injected during planning and during download,
  for both a drill and an export: no verdict for the old copy is shown,
  and no destination byte is sent (R2-1, following `agent_test.go:31`).
- **One history boundary function**, shared by the door and the restore,
  with tests at a snapshot's exact upload second and a transaction-1 file.
- **Envelopes don't cross.** An export envelope is refused by the
  app-secret reader, and every app-secret version by the export opener.
  Changing any bound field fails to open.
- **The destination client** refuses each address class, plain HTTP,
  redirects and proxy variables, including a name that resolves public at
  setup and private at connect.
- **Export invariants.** A recording fake store is the destination. A
  seeded simulation over random failures (restore errors, integrity
  failures, provider 403s, 5xx and timeouts, short disk, deadline hits, a
  plan downgrade mid-run, a box restart mid-run) checks after each run:
  no list, delete or unconditional PUT was ever sent; no PUT reused an
  attempt key; every manifest's objects exist in its own attempt; nothing
  was uploaded for a copy that failed integrity; drills got their budget;
  the published record holds every finished host; no host was restored
  twice in one night; no instance woke.
- **Verdict validity.** Several boxes publish; a move, a restore, a
  deletion, a recreate and a box leaving the roster each hide the old
  verdict. A record overwritten with its change-index bump lost is read
  within 6 hours.
- **Production-wired witnesses:** the door through the real router and
  gate; the export through the real nightly run against MinIO in CI,
  restored and opened with plain `sqlite3` and decrypted with `age`.
- **Dev check after each slice's roll:** slice 1, the tab matches
  `db pull`; slice 2, the test line appears within a day and hides after
  a move; slice 3, a Hetzner bucket on dev receives a copy that opens.

## 13. Left to the builder

- The file cap for the planner, and the exact budgets (45 minutes, 3
  hours, 30 minutes are starting points).
- Multipart thresholds per provider.
- The tab's layout, using the console mockup kit.

## 14. Astra round 1: dispositions

| # | Sev | Finding | Disposition |
|---|---|---|---|
| R1-1 | P1 | put-only does not make copies immutable | Accepted: create-only required and tested (refusal 2), unique attempt keys, the tamper-proof claim left to the owner's object lock (refusal 1) |
| R1-2 | P1 | export credential needs its own purpose | Accepted: new envelope version binding purpose and every destination field; console trust stated; owners emailed on every change |
| R1-3 | P1 | owner endpoints open an outbound path from boxes | Accepted: separate destination client, HTTPS, no redirects or proxies, `egressaddr` classes and fence checked at each connect; LAN destinations refused (F2) |
| R1-4 | P2 | files manifest can't prove time or completeness | Accepted by cutting: no files line until durability step 6 publishes per-host evidence (refusal 8) |
| R1-5 | P2 | per-box verdicts lack move and deletion invalidation | Accepted: verdicts bound to their copy, `copy_since`, whole-contribution replace, `RemoveVerifyEntry` migrated |
| R1-6 | P2 | the drill box may not hold the live database | Accepted: counters compared only on the lease holder; otherwise unknown |
| R1-7 | P2 | `history_from` isn't a valid restore boundary | Accepted: one boundary function shared with the restore |
| R1-8 | P2 | exports can starve drills | Accepted: drills first in their budget; export deadlines, one retry, 3-hour capacity; publish every 10 minutes |
| R1-9 | P2 | the disk check doesn't bound the work | Accepted: pinned TXID, full reservation plus floor, enforced byte limits |
| R1-10 | P2 | partial uploads have no retry contract | Accepted: attempt directories, manifest last, retries never reuse |
| R1-11 | P2 | forwarding has no metadata-only operation | Accepted by cutting: other regions "not shown" in slice 1 (refusal 7); F1 follows |
| R1-12 | P2 | one scope can't say which box changed | Accepted: per-box scopes, initial list, conditional reads, 6-hour relist |
| R1-13 | P2 | the planner's listing cost is understated | Accepted: ten levels budgeted, deadline, file cap, singleflight |
| R1-14 | P2 | a regional pass isn't an instance's copy | Accepted by cutting: off-account shown only as regional progress in the operator view (refusal 8) |

## 15. Astra round 2: dispositions

| # | Sev | Finding | Disposition |
|---|---|---|---|
| R1-1 | P2 (partial) | versioning alone isn't tamper-proof | Accepted: refusal 1 names only owner-enforced retention the uploader's key can't bypass |
| R1-5 | P2 (partial) | completion time vs `copy_since` misses a move during the read | Accepted, Astra's recommended choice: the `dbreads` identity bracket around every read; verdicts bound to that identity; `copy_since` compared with the bracket's opening |
| R1-12 | P2 (partial) | a LIST can't recover a lost bump on an overwritten key | Accepted, Astra's recommended choice: `ReadGate` with a 6-hour maximum age forces conditional GETs; the LIST only finds new and deleted keys |
| R2-1 | P1 | the export's identity check doesn't cover the whole read | Accepted: the same bracket, second check before any destination byte |
| R2-2 | P2 | sharing the region refusal would break `db pull` forwarding | Accepted: intrinsic classification shared, region availability per operation, with a test |
| R2-3 | P2 | drills-first contradicts one restore per host | Accepted: drills skip exporting hosts; the export is that host's drill |

## 16. Astra round 3 (final): dispositions

READY AFTER FIXES, no new findings. R1-1, R1-5, R2-1, R2-2 and R2-3 FIXED.
R1-12 PARTLY: §9 omitted the backstop's conditional GETs. Accepted and
applied in rev 3.1.

## 17. Fable 5.2 guidance: dispositions

PROCEED WITH CHANGES (`FABLE-GUIDANCE-member-backups.md`). Code claims
checked: `class.go:20-21` and durability §4.4 confirm the known gaps; no
record of an instance's last sleep exists.

| # | Guidance | Disposition |
|---|---|---|
| F-1 | say "no copy" where we know there is none | Accepted: non-sleeping instances and non-HA files say so; "not shown" kept for real unknowns |
| F-2 | slice 1 thin but worth it; keep "get a copy" for other regions; don't announce it as backups | Accepted |
| F-3 | anchor "copied up to" | Accepted: worded as the last change saved |
| F-4 | split slice 2; per-box records first | Accepted: 2a and 2b |
| F-5 | coverage target, not only a time budget | Accepted: 7 days, operator alert past it |
| F-6 | a pull credential before the managed export | Accepted by Paul (D7): §5a, slice 3a |
| F-7 | check providers honour create-only before 3b | Accepted: the provider probe gates 3b's plan |
| F-8 | owner verify, files on the line, staleness email, deferred drill, 7-day history, conditional "we've been alerted" | Accepted, each in §3, §5 or §8 |
| F-6b | reject a scheduled download link | Agreed: the console never holds a restored database |
