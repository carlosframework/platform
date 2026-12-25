# Media conversion: video and audio in, playable files out

**Date:** 2026-11-16, revision 8 (Astra round 7's P2s, §13)
**Status:** APPROVED by Paul, 2026-11-16, with every recommendation in §12
(decision 11: fine for dev and the spike; H.264/AAC licensing checked before
flagship charges for it).
**Asked for by:** Paul, 2026-11-16. Rulings: amadan discussion 1120.
**Builds on:** the PDF service's door, credential, plan cap and fair-use
shape (`2026-11-02-pdf-service-design.md`).
**Amends:** the media roadmap (`2026-09-07-media-platform-roadmap-design.md`),
stage 3's first product and part of stage 5. See §11.
**Review budget:** AGENTS.md "Stopping rules". Rounds 4 to 7 were approved
by Paul beyond the three; round 7 had no P1, so review is closed.

Marks: **(paul R-F)**, **(paul R-C)** Paul's rulings; **(astra R3-N)**,
**(astra R4-N)**, **(astra R5-1)** findings of rounds 3 to 5; **(paul R-A)**,
**(paul R-X)**, **(paul R-K)** his rulings on audio, limits and keys;
**(astra R6-N)** round 6; **(my call)** the author's,
cheap to overturn; **(estimate)** not measured; **(unverified)** not checked
against a source in this tree.

## 1. Intent

A phone hands an app a file that plays nowhere reliably: HEVC in a `.mov`, 4K
at 60 frames a second, rotation held in metadata. A browser hands it a WebM
voice recording that Safari will not play. This design makes conversion a
**platform service**. The app uploads the original straight to its own store
bucket, asks the console to convert it, and polls. For video the platform
writes one H.264/AAC file, an HLS playlist over that same file, and a poster;
for audio, one AAC file, its playlist and a waveform. The app serves them the
way it serves its other objects.

The platform is for people building apps, so the limits on one file are
generous and the account's plan allowance is what limits use **(paul R-X)**.

First consumer (non-normative): a social app with content-addressed public
media that caps uploads at 8 MiB today and is moving its blobs into a store
bucket. Nothing here is specific to it.

## 2. Goals, non-goals, anti-goals

**Goals**

- G1. Any app with a store and a Service credential converts a video or an
  audio file with one HTTP call and a poll. No operator grant, no per-app
  switch.
- G2. Video: one rendition, H.264/AAC, at most 720p, never upscaled, in a
  single fragmented MP4 that plays progressively with `Range` and is also an
  HLS stream through a byte-range playlist; plus one JPEG poster. Audio
  **(paul R-A)**: one AAC rendition in the same container and playlist form,
  loudness-normalised, with a waveform and the duration.
- G3. The source goes app to store directly, and browser uploads work,
  multipart included (§5.6).
- G4. Bad input is refused up front with a named error: at the door when the
  door can know, at the probe otherwise.
- G5. The plan allowance limits use, not the size of one file **(paul R-X)**,
  and no engine runs while nothing is being converted **(paul R-F)**.

**Non-goals**

- **Encrypted media**, video or audio. The platform cannot convert
  ciphertext; apps whose users encrypt client-side convert on the device.
  Ciphertext fails the probe as `unsupported_container`.
- **Cancel, delete, retry and re-encode (paul R-C).** The door is POST and
  GET. An app that no longer wants a result ignores it.
- **Live streaming (paul R-A: deferred)**, a ladder, AV1 output, DASH,
  captions, DRM, serving (the roadmap's stage 1), callbacks, environment
  stores, a client library, and stores of unknown provenance (§5.2). Long
  video makes the ladder more valuable; the layout keeps room for it (§5.1).

**Anti-goals:** an engine with authority over tenant buckets; conversion of an
object the scanner has tagged infected; an account spending engine time its
allowance does not cover; job state in more than one place **(paul R-C)**.

## 3. Where things stand on `main` (15b1ee6b)

- **The store user's policy** allows `GetObject`, `PutObject`, `DeleteObject`
  and `GetObjectTagging` under the whole bucket
  (`internal/objstore/aws.go:192-199`), so an app can write under any prefix.
  It denies reading infected objects only when the record's `Enforce` is set
  (`aws.go:228-237`) and denies `PutObject` past the storage grace
  (`aws.go:238-247`).
- **A store record does not say whether its bucket was minted or adopted**
  (`internal/objstore/objstore.go:66`), and the grant walk takes an adopted
  name without comparing it to the minted one
  (`internal/objstore/walk.go:245-250`).
- **Nothing sets bucket CORS or a lifecycle rule on a store.** No
  `PutBucketCors` call exists under `internal/`, `cmd/` or `infra/`.
- **The console's role** lists and deletes in store buckets, can mint a key
  for any store user, and reads objects only when scanning is on
  (`infra/modules/region-host/main.tf:847-862`, `911`, `963-972`). It cannot
  read a store secret: it only seals (`internal/appconfig/sealer.go:18-23`).
- **Only the AWS store backend exists** (`cmd/console/main.go:1093-1094`), in
  one region (`main.go:1098`).
- **The PDF service is the shape to copy:** Service-role doors
  (`internal/console/routedecls.go:1028-1032`), limiter (`pdflimit.go:25`),
  plan check refusing at twice the limit (`planpdf.go:8-27`),
  `plans.Limits.PDFRendersMonth` (`internal/plans/catalog.go:53`), a console
  table (`internal/console/store.go:378`). The live catalog
  (`deploy/billing/catalog-2026-11-15-v1.json`) gives PDFs 100, 2,000, 4,000
  and 40,000 a month across four plans and has no PDF pack.
- **The console purges apps and deletes accounts in its own code**
  (`internal/console/ownership.go:386`, `785`).

## 4. Approach and rulings

Paul chose a platform engine over conversion on the device (kept for encrypted
media) and conversion at the edge (minutes of CPU on the box that terminates
every tenant's TLS). His rulings of 2026-11-16:

- **R-F: the engine is one ECS Fargate task per execution.** It supersedes
  R-L (Lambda), which round 3 showed could not keep a compromised codec away
  from the runtime protocol and the function's credentials. A Fargate task is
  not reused, has no runtime API, and can run with no credentials at all.
- **R-C (stopping rule 2): one place for the lifecycle.** No cancel, delete or
  requeue; one row per job in the console's database.
- **R-A: on-demand audio is in scope; live streaming is deferred.**
- **R-X: no tight per-file limits.** "The platform is for app implementors,
  so in that sense, there probably shouldn't be too much of a limit on what
  videos and audio files they can process." The 3-minute, 512 MiB premise of
  earlier revisions is gone. Per-file caps are generous and the plan
  allowance is the limiter (§7).
- **R-K: no long-lived key.** The console assumes the conversion role from
  its own instance role, so a grant lasts at most one hour. Every execution
  must finish inside that hour, on a task large enough to do so (§7.1).

## 5. The design

### 5.1 The presets and their outputs

Two presets. Every admitted source is re-encoded **(my call)**.

**`video-720p`**

- Video: H.264 High, `yuv420p`, at most 1280 by 720 in either orientation,
  aspect kept, never upscaled, rotation applied, at most 30 frames a second, a
  keyframe every 2 seconds, constant quality under a ceiling of 2.5 Mbit/s.
  HDR is tone-mapped to SDR.
- Audio: AAC-LC stereo, 48 kHz, 128 kbit/s; none if the source has none.
- Container: one fragmented MP4, 4-second fragments, with an HLS version 7
  playlist (`EXT-X-MAP`, `EXT-X-BYTERANGE`) over the same file.
- Poster: one JPEG at output size, one second in, or the midpoint of a shorter
  clip.

**`audio-aac` (paul R-A)**

- Source: an audio file, or the first audio track of a video file.
- Audio: AAC-LC at 48 kHz; mono at 64 kbit/s when the source is mono,
  otherwise stereo at 128 kbit/s, with more channels mixed down to stereo.
- Loudness **(astra R6-5)**: one linear gain, never dynamic processing. The
  gain is the smaller of what brings integrated loudness to -16 LUFS and
  what brings the true peak to -1.5 dBTP. The peak ceiling wins, so a quiet
  recording with a loud moment ends below -16 LUFS, and dynamics are never
  compressed. A source with no measurable loudness (silence) gets no gain
  and converts to silence with all-zero peaks. -16 is the usual target for
  speech on phones **(my call)**.
- Container: the same fragmented MP4 and byte-range playlist.
- Waveform: `peaks.json`, `{"version": 1, "duration_ms": N, "peaks": [...]}`
  with exactly 1,000 integers from 0 to 255: the peak absolute amplitude of
  the normalised mono mix in each of 1,000 equal slices of the duration.
- No poster.

Both drop source metadata, location included. Outputs are immutable and
belong to one execution:

    derived/<source key>/<etag>/video-720p/<execution id>/video.mp4
                                                          video.m3u8
                                                          poster.jpg
    derived/<source key>/<etag>/audio-aac/<execution id>/audio.mp4
                                                         audio.m3u8
                                                         peaks.json

`<etag>` is the source's ETag without quotes
(`internal/objstore/clamav.go:517`). Each PUT is create-only (`If-None-Match:
*`, signed). **Every output stays under the 5 GB a single PUT carries (paul
R-X):** three hours of video at the bitrate ceiling is about 3.5 GB
(§11 A9), and eight hours of audio about 0.5 GB; the handler fails
`output_too_large` rather than exceed it. A later ladder preset is a sibling directory. The app learns the
keys from the job (§5.2); no platform code reads the tenant's bucket to learn
what was converted, and there is no `result.json` **(my call under R-C: it
added a writer and no authority)**.

### 5.2 The door

    POST /api/cli/apps/{account}/{app}/media/conversions
    GET  /api/cli/apps/{account}/{app}/media/conversions/{id}

Both register with `svcrole.Allow(svcrole.Service)` and resolve the app
through `apiAccountApp`, as the PDF and scan doors do. The credential is the
one an app holds for PDFs or scanning.

POST takes strict JSON, `{"key": "uploads/a1b2.mov"}`, with an optional
`preset` (`video-720p`, the default, or `audio-aac`) and an optional `class`
(`short` or `long`, §7.1; by default the source's size picks it). Checks run
in order and stop at the first failure:

| Check | Refusal |
|---|---|
| no engine configured (`CARLOS_MEDIA_ENGINE`) | 503 `not_configured` |
| key empty, over 512 bytes, control characters, or under `derived/` | 400 `bad_key` |
| unknown preset | 400 `unknown_preset` |
| no provisioned default store | 409 `no_store` |
| store provenance not established (below) | 409 `store_unverified` |
| store region is not the engine's region | 409 `no_engine_in_region` |
| store record has `writes_denied` | 402 `store_writes_denied` |
| HEAD of the key: absent | 404 `source_not_found` |
| HEAD of the key: denied (an infected verdict lands here, §5.4) | 409 `source_unreadable` |
| size zero or over the cap (§7.1) | 413 `source_too_large` |
| plan cap (§7.3) | 402 from `capCopy` |
| fair use (§7.2) | 429 or 503 with `Retry-After` |

A passing request inserts the job row and answers 202 with the job. The store
checks and the insert run under the app's store walk lock
(`internal/console/storelock.go:9`), so they cannot interleave with a store
teardown **(astra R3-4)**.

**The job id** is the first 32 hex characters of the SHA-256 of `"v1"`, the
key, the ETag, the preset and the class, each followed by a zero byte, so a
resubmission in the long class is a new job **(astra R6-4)**. A job belongs to
one **store incarnation** (below), so the door looks rows up by account, app,
incarnation and job id. A repeat POST answers 200 with the existing job,
whatever its state, and starts nothing. A `failed` job stays failed.

**GET** answers the job: `id`, `state` (`queued`, `running`, `done`,
`failed`), `error` (`code`, `message`), and on `done` the source's duration,
dimensions and codecs, the ffmpeg version, and each output's key, size, ETag,
content type and dimensions.

**Store provenance and incarnation.** Conversion relies on properties of the
bucket, so eligibility is established, never inferred from its name.

- A store whose bucket this deployment's walk itself created records that in
  its store record at creation. An adopted name never does.
- Any other store qualifies through a one-time verification the door runs on
  first use and records. It checks that the bucket has the name the platform
  would mint, is owned by the deployment's account, is in the store region,
  uses SSE-S3 and not SSE-KMS, has versioning off, and has no bucket policy,
  lifecycle or CORS configuration the platform did not write.
- Either record carries a random **incarnation id**, minted with it. Teardown
  removes the store record, so a recreated store has a new one and never
  inherits an old store's rows **(astra R3-4)**.
- A store that fails is refused `store_unverified` with the failing check, and
  is verified again on the next submission.

### 5.3 The job row: the one place the lifecycle lives (paul R-C)

A console table `media_jobs`, one row per job, changed only in database
transactions. It holds: account, app, store incarnation, job id, key, etag,
bytes, preset, bucket, `state`, `execution_id`, `task_arn`, `dispatched_at`,
`class`, `granted_s`, `deadline_s`, `task_stopped`, `start_failures`,
`charged_ms`, `settled`,
`source_ms`,
`result`, `error`, `cleanup_due`, `retired_at`.

**Transitions.** Each is one transaction.

| Step | From | To |
|---|---|---|
| submit | no row | `queued` |
| dispatch | `queued` | `running`; a new random `execution_id`; `dispatched_at`; `granted_s` and `deadline_s`, chosen so their reservation fits the allowance (§7.3); `task_stopped` false |
| task recorded | `running` | `task_arn` set |
| launch rejected (astra R4-4) | `running`, `RunTask` answers with failures, or with a 4xx, and no task was created | `task_stopped`; `start_failures` + 1; then as "never started" |
| never started | `running`, ECS says stopped with no start time | `task_stopped`; `start_failures` + 1; back to `queued` uncharged if the cause is retryable and this is the first, otherwise `failed` (`engine_unavailable`), settled, uncharged |
| finished (A11) | `running`, ECS says not yet stopped, result read and reports success, outputs checked, not retired | `done`; still unsettled, `task_stopped` false |
| done, stopped (A11) | `done` and unsettled, any stop, or ECS shows no such task and its record retention has passed | still `done`; `charged_ms` from ECS, or the full bound; `settled`; `task_stopped`; `cleanup_due` now |
| stopped, success | `running`, exit 0, result read, outputs checked, not retired | `done`; `charged_ms` from ECS; `settled`; `task_stopped`; `cleanup_due` now |
| stopped, failure | `running`, any other stop | `failed` with the error from the result object if one exists; otherwise from the exit codes ECS reports (astra R7-2): `codec` exit 75 is `grant_expired`, `deadline` exited first is `deadline_exceeded`, anything else is `engine_failed`; `charged_ms` from ECS; `settled`; `task_stopped`; `cleanup_due` now |
| unknown | `running`, ECS shows no such task and its record retention has passed | `failed` (`engine_lost`); `charged_ms` the full bound; `settled`; `task_stopped`; `cleanup_due` when the grant expires |
| cleanup | `cleanup_due` reached | the result object deleted, and the three outputs unless the row is `done`; `cleanup_due` cleared |
| retire | any row of an app, account or store being removed | `retired_at` set; a `queued` row becomes `failed` uncharged; the task of a `running` row, or of a `done` one not yet stopped (A11), is stopped and the row settles by the rows above |

- **Dispatch** is a console pass: the oldest `queued` row of the account
  served least recently, within the limits of §7.2. Under the store walk lock
  it re-checks the store record and incarnation and commits the transition.
  Then it mints the grant (§5.4) and calls `RunTask` with the execution id as
  the idempotency token and the `startedBy` value, and records the task ARN.
- **Tracking (paul R-F).** The pass reads every row with `task_stopped` false
  from ECS by task ARN. ECS is the source of the task's state and of its
  start and stop times. A console restart therefore loses nothing: it
  re-reads the same rows.
- **Recovery without an ARN (astra R4-3).** A crash, or an ambiguous
  transport error from `RunTask`, can leave a `running` row with no ARN. The
  pass then lists the cluster's tasks twice, once with desired status
  `RUNNING` and once with `STOPPED`, describes them, and takes the one whose
  `startedBy` is the row's execution id. It saves that ARN before anything
  else, then settles by the ordinary rows. It never calls `RunTask` again
  for that execution: re-minted transfers would be a different request. If
  neither list has the task once ECS's retention has passed (the row's full
  bound plus an hour after dispatch), the row is "unknown".
- **The deadline (astra R5-1)** is enforced in one place, inside the task
  and outside the codec: a second essential container that sleeps for the
  row's `deadline_s` and exits, at which ECS stops the whole task (§5.5). It
  does not depend on the console, a schedule or the codec. **The full bound**
  on an execution's run time is `deadline_s` plus the 30-second stop grace. A
  running execution is reserved at its full bound, and one whose ECS record
  has expired is charged it. A task stopped this way fails
  `deadline_exceeded`.
- **Charge.** ECS's stop time minus its start time. ECS keeps a stopped
  task's record for about an hour **(unverified)**, so "unknown" arises only
  when the console was down longer than that.
- **Never started, or rejected at launch (astra R4-4).** No capacity, a
  failed image pull, or `RunTask` refusing the request: no engine time, and
  nothing written. A definitive rejection releases the row's place at once,
  in its own transaction. One return to `queued` for a retryable cause adds a
  counter and no obligation **(my call)**. A task that ran and failed is
  never retried.
- **Commit.** While the task runs (A11), and again for exit 0 if the row is
  not `done` by then, the console reads the result object (§5.4) and HEADs
  the three outputs against the sizes it reports. A retired row never
  commits `done`.
- **Cleanup** runs only after the task is confirmed stopped, so nothing is
  still writing and one deletion is complete.
- **Retire (astra R3-4).** App purge, account deletion and **store destroy**
  (`internal/console/appsettings.go:1629`) each retire the affected rows.
  Store destroy does it under the store walk lock, calls `StopTask` for
  running rows, and **refuses to destroy the store until every one of its
  rows has `task_stopped`**: until then a task could still write. Retired rows
  are invisible to the door and are kept until settled and cleaned.
- **Pruning.** A row is deleted only when it is settled, its task is stopped,
  its cleanup is done, and it is either retired or `failed`, 90 days after it
  ended. `done` rows of a live store are kept: they are the registry of what
  was converted, and a future stage-1 fence must read them.

**Invariants.**

- **I1. Discoverable.** Every job that is not terminal and settled is a
  `queued` or `running` row, or a `done` one whose task has yet to stop (A11),
  and the pass finds work only by querying rows.
- **I2. Charged exactly once.** `settled` goes from false to true in the
  transaction that writes `charged_ms` and the terminal state, and nothing
  writes `charged_ms` afterwards. A row that was already `done` (A11) keeps
  that state in the same transaction.
- **I3. Never undercharged.** `charged_ms` is at least the time ECS reports
  the task ran, or the row's full bound when ECS cannot say.
- **I4. Obligations retained.** A row that is unsettled, has `cleanup_due`
  set, or has `task_stopped` false is never deleted.
- **I5. One execution.** A `done` row's outputs are the keys of its own
  `execution_id`, and no other execution ever held a request for them.
- **I6. Capacity (astra R3-3).** The number of rows with a dispatched
  execution and `task_stopped` false never exceeds the dispatch cap, whatever
  their state or retirement.
- **I7. Store lifetime (astra R3-4).** No row is admitted, dispatched or
  committed against a store incarnation other than its own, and a store is
  not destroyed while one of its rows has `task_stopped` false.
- **I10. Done is an answer (A11).** A row that becomes `done` stays `done`,
  with the same execution, result and source length, whatever its task does
  afterwards.

**The simulation.** The plan's first build task is `internal/sim/mediajobs`: a
randomized interleaving of submit, dispatch, launch rejection, an ambiguous
launch error, task start failure, task stop, a crash after launch with the
task finishing before recovery, task record expiry, console restart, cleanup,
app purge, store destroy and recreate, and two accounts' audio and video jobs
dispatched and settled concurrently, including runs that end exactly at the
deadline and inside the stop grace, against the real transition code and a
fake engine whose tasks keep running until stopped, checking I1 to I7 and
that no account is ever reserved or charged past its allowance **(astra R4-3,
R4-4, R6-3)**.

### 5.4 Authority

- The deployment has one **conversion role**, assumable only by the console's
  instance role. It allows `GetObject` under the store bucket prefix,
  `PutObject` under `derived/` in those buckets, and `PutObject` under
  `media-results/` in the deployment bucket. It carries two unconditional
  Denies: reading any object tagged infected, and any PUT that sets a scan
  tag (the rule of `aws.go:200-226`). Infected sources are therefore refused
  whatever the store's `Enforce` flag says, at the door's HEAD and at the
  task's GET.
- **No standing key (paul R-K; closes astra R6-2).** There is no IAM user and
  no stored credential. A role assumed from a role lasts at most one hour
  **(unverified)**, so for each execution the console assumes the conversion
  role for one hour, with a session policy narrowing it to the one bucket
  and the one result key, and presigns five transfers: a GET for the source
  with `If-Match: <etag>` signed; three create-only PUTs for the outputs; one
  create-only PUT for the result object,
  `media-results/<execution id>.json`. The credentials never leave the
  console.
- **The hour is the engine window.** A transfer begun before the grant
  expires completes; one begun after is refused by the store. So the
  download, every resume of it, and the start of the last upload must all
  fall inside the hour. An execution that misses it fails `grant_expired`
  and is charged the time it ran. The deadline is at most 50 minutes (§7.3),
  which leaves the margin.
- **The result object (paul R-F)** carries the probe facts, the output sizes
  and ETags, the ffmpeg version, or a named error. It lives in the deployment
  bucket, where no tenant can write, so an app cannot forge the duration its
  plan is charged for. The console reads it with its own role, on each
  pass until the row is `done` or settled (A11), bounded to 64 KB, and deletes it in cleanup. It is a message, not state: the row is
  the authority.
- `writes_denied` is refused at the door and again at dispatch. A store that
  becomes write-denied later lets that one execution finish.
- **The task has no role and no credentials (paul R-F).** It works only
  through the five transfers.

To prove on dev first **(unverified)**: the tag-conditioned Deny holds for a
GET and HEAD presigned by the assumed role, and a presigned PUT with a signed
`If-None-Match: *` is refused when the object exists.

### 5.5 The engine: one Fargate task per execution (paul R-F)

`infra/modules/media-engine` creates an ECS cluster, a task definition, an
image repository, the network below, the conversion role, and the console's
new permissions: assume that role; `RunTask`, `DescribeTasks`, `ListTasks`
and `StopTask` on this cluster and task definition, and reading that task
definition; and `iam:PassRole` for
the task execution role only. It also creates the **reaper**: a minimal
function on a one-minute schedule whose role allows `ListTasks`,
`DescribeTasks` and `StopTask` on this cluster and nothing else. It handles
no tenant input and stops any task more than 70 minutes old. It is a
backstop; **no bound in this spec rests on its timing (astra R5-1)**. The
module's one output is the console variable `CARLOS_MEDIA_ENGINE`. Unset, the
door answers 503. The module fails its precondition if its region is not the
store region; on dev and flagship both are `eu-west-1` **(as reported; those
roots are outside this tree)**.

**The task** has two containers from the same arm64 image, pinned by digest,
both essential, each with `stopTimeout` set explicitly to 30 seconds.

- **`deadline` (astra R5-1)** sleeps and exits. The console passes it two
  values as container overrides: the job's relative deadline and the
  grant's absolute expiry. It sleeps until the earlier of its own start plus
  the deadline, and the expiry less the 30-second stop grace, and exits at
  once if that moment has already passed, so a task that waited in
  `PENDING` past its grant never converts (astra R7-1). It reads the time
  from the task's clock, which Fargate keeps synchronised
  **(unverified; a spike drill)**.
  ECS documents that when an essential container stops, every other
  container in the task is stopped
  (https://docs.aws.amazon.com/AmazonECS/latest/developerguide/task_definition_parameters.html)
  **(unverified; a spike drill)**. The console sets the sleep per job as a
  container override on `deadline`, which nothing inside the task can change.
- **`codec`** runs the handler: it downloads, probes, converts (§6), uploads,
  writes the result object and exits. It **depends on `deadline` with
  condition `START` (astra R6-1)**, so it cannot start before the timer is
  running, and if the timer fails to start the task fails without `codec`
  ever running. Non-root, a read-only root filesystem, every capability
  dropped, and the task's ephemeral storage as its only writable space. That
  storage bounds a job's bytes and files; filling it ends that task alone.

**The refusal gate (astra R6-1).** Before it dispatches against a task
definition revision, the console reads that revision and refuses it unless:
both containers are essential; `codec` depends on `deadline` with `START`;
both stop timeouts are 30 seconds; there is no task role, no `pidMode` and no
volume shared between the two. A refused revision takes no work and the door
answers 503 `engine_misconfigured`.

`codec` cannot reach the timer by ordinary means: it is non-root with no
capabilities, so it cannot signal another container's processes or set the
clock; the containers have separate process namespaces and filesystems and
share no volume; `deadline` listens on nothing; and each has its own CPU and
memory reservation. **What the bound trusts:** Fargate's process isolation
between containers, its scheduling of the timer, the kernel the two
containers share inside the microVM, and ECS's essential-container
termination. It is not a defence against a kernel escape from `codec`. The
microVM boundary to other tasks is unaffected.

**Size per preset and class (paul R-K).** The console sets CPU, memory and
ephemeral storage per job from the table in §7.1, as task overrides
**(unverified that Fargate accepts them per run)**; otherwise the module
defines one task definition per row of that table, and the gate above
applies to each.

**Isolation (closes astra R3-1).** AWS documents that each Fargate task has
its own isolation boundary and does not share the underlying kernel, CPU,
memory or network interface with another task
(https://docs.aws.amazon.com/AmazonECS/latest/developerguide/security-fargate.html),
and a task runs once and is never handed a second execution **(unverified;
confirmed in the spike)**. There is no runtime API inside it to take over.

**Credentials (closes astra R3-2).** The task definition has **no task role**,
so the container credentials endpoint has nothing to serve. The task
execution role, used to pull the image and write logs, is used by the Fargate
agent and is not offered to the container. Fargate tasks cannot reach the
instance metadata service. The spike proves all three from inside the
container, and that the task metadata endpoint yields no credential
**(unverified)**.

**Inputs.** The console passes the execution id, preset, limits and the five
transfers (method, URL, exact signed headers) as one container environment
override. Overrides are limited to 8,192 characters **(unverified)**, so the
payload sends the session token, bucket and output prefix once; the builder
proves the longest admitted key fits. Overrides can be read by any principal
in the account allowed to describe tasks, and appear in its audit trail. The
transfers expire with the grant, and the handler never logs them.

**Network.** The module creates a small VPC of its own with no internet
gateway and no NAT **(my call: R-F said the console's VPC, but the DNS rule
below applies to a whole VPC, and the console never connects to a task)**. It
has an S3 gateway endpoint, interface endpoints for the image registry (two)
and for logs, and a security group whose only egress is S3 and those
endpoints. The S3 endpoint's policy admits requests signed by the conversion
role for buckets under the store prefix and for `media-results/`, and reads
of the registry's layer bucket for the image pull.

**Endpoint policies (astra R4-1).** An interface endpoint with no policy
admits any caller's credentials, so a hostile file could bring its own. All
four endpoints therefore name their principals:

- S3 gateway: the conversion role, for the buckets above. The layer bucket is
  read-only (`GetObject`) for any principal, because the registry signs those
  requests; nothing can be written through that statement.
- Registry API and registry Docker endpoints: the task execution role only,
  and only the image-pull actions, scoped to the engine's repository. The
  token action (`ecr:GetAuthorizationToken`) cannot be scoped to a
  repository.
- Logs: the task execution role only, and only `CreateLogStream` and
  `PutLogEvents` on the engine's log group.

**Activation gate:** conversion stays off in a deployment until requests
signed with an unrelated account's credentials have been shown to be refused
at all four endpoints; until `codec` has been shown not to start before
`deadline` is running, nor at all when `deadline` fails to start **(astra
R6-1)**; and until the deadline container has ended a task whose `codec`
ignores every signal and tries to signal or kill the timer, with the console
stopped **(astra R5-1)**.

**DNS (astra R3-2).** A security group cannot stop queries to the VPC
resolver. A Route 53 Resolver DNS Firewall rule on this VPC allows the S3,
registry and logs names for the region and blocks every other name. With no
credentials in the container, what a compromised codec could leak is this
job's own source and its five transfers, which expire; the rule closes that
too.

**Image build, release and rollback.** CI builds the arm64 image from a
Debian 13 base with Debian's ffmpeg and the pure-Go handler, on every release
and weekly, so security updates arrive by rebuild. A deployment copies it into
its repository and pins the digest in its root; rollback is the previous
digest. `carlos system media status` shows the digest, its build date and
ffmpeg version, the queue, running tasks and 24 hours of results, and warns
when the image is over 30 days old. Whether amadan's CI can build arm64
images is for the builder to establish **(unverified)**.

### 5.6 Uploads from a browser

In scope: a phone video that cannot be uploaded from a web page is not "just
working".

    carlos store uploads enable --app shop --origin https://shop.example.com
    carlos store uploads status|disable --app shop

- A member verb on the member's own bucket **(my call)**. Origins are
  explicit: `https://` and a host, no wildcard, at most 8, plus
  `http://localhost:<port>`. With none given, the app's ready platform
  hostnames at that moment are used and printed; nothing reconciles them.
- The store must pass §5.2's provenance check. The walk writes one CORS rule
  (`GET`, `HEAD`, `PUT`; any request header; `ETag` exposed; one hour) and
  one lifecycle rule aborting incomplete multipart uploads after a day. It
  never replaces a configuration the platform did not write.
- The store user's policy gains `s3:AbortMultipartUpload` and
  `s3:ListMultipartUploadParts` for that store. The builder checks the
  permissions boundary allows both.

**Large files (paul R-X).** A single presigned PUT carries up to 5 GB
**(unverified)**; above that an upload must be multipart, and for anything
over a few hundred megabytes from a phone it should be. The app's server
starts the upload, presigns each part, and completes it with the part ETags
the browser read back, which is why `ETag` is exposed and the two multipart
actions are granted. The docs page carries the recipe. A multipart object's
ETag is not a content hash; conversion treats every ETag as an opaque version,
so nothing changes. Native apps need no CORS.

### 5.7 CLI, docs, and an app end to end

    carlos media convert <key> --app shop [--preset audio-aac] [--wait]
    carlos media status <id> --app shop
    carlos system media status

A docs page `docs/site/media-conversion.md`, `docs/site/cli.md` headings for
every verb, a plans-page row, and one residency sentence: conversion happens
in the store's region. Its walkthrough, for app `shop` on `shop.example.com`:

```
# once
carlos store uploads enable --app shop --origin https://shop.example.com
carlos services create --role service --app shop media
carlos secrets set --app shop CARLOS_SERVICE_TOKEN=<secret>

# per upload, on the app's server
1. presign PUT uploads/<id>.mov          -> the browser uploads to it
2. POST $CARLOS_CONSOLE/api/cli/apps/<account>/shop/media/conversions
     Authorization: Bearer $CARLOS_SERVICE_TOKEN
     {"key": "uploads/<id>.mov"}         -> 202 {id, state}
3. GET  .../media/conversions/<id>       every few seconds until done
4. store the three output keys from the answer
```

**Serving.** The playlist names the video by the relative URL `video.mp4`, and
a player resolves that against wherever the playlist finally came from. So the
app **proxies the playlist from its own origin**, beside its MP4 route
(`/media/<id>/video.m3u8`, `/media/<id>/video.mp4`), and never redirects it.
The MP4 and the poster may be proxied with `Range` or redirected to a
presigned GET.

**Deleting.** When an app deletes a source it deletes `derived/<source key>/`
too. Every user-facing string goes through copy review before it is written.

## 6. Security: ffmpeg and hostile input

Treat every source as an exploit attempt.

**Download.** The handler streams the source to disk in one GET, resuming a
broken connection with a `Range` request under the same signed `If-Match`. It
enforces the byte cap as it goes **(paul R-X)**. A resume after the grant has
expired is refused by the store and fails the execution `grant_expired`
**(paul R-K)**. The result PUT has expired with the same grant, so the
handler reports this by exiting with code 75, reserved for it, and writes no
result object **(astra R7-2)**.

**Before ffmpeg starts.** The handler reads the first bytes in Go and accepts
these families: ISO BMFF (`ftyp`: MP4, MOV, 3GP, M4A) and Matroska/WebM
(EBML) for both presets; for `audio-aac` also MP3, WAV, FLAC and Ogg **(paul
R-A)**. Anything else is `unsupported_container` and ffmpeg never runs.

**Probe before transcode.** `ffprobe` runs with the demuxer forced to the
sniffed family. The handler takes the first video and first audio stream
(`audio-aac`: the first audio stream only), ignores every other stream, and
checks, exiting before any encoding:

| Condition | Error |
|---|---|
| `video-720p`: no video stream. `audio-aac`: no audio stream | `no_video`, `no_audio` |
| video codec not H.264, HEVC, VP8, VP9 or AV1 | `unsupported_video_codec` |
| audio codec not AAC, Opus, Vorbis, MP3, FLAC or PCM | `unsupported_audio_codec` |
| a side over 4096, or more pixels than 3840x2160 | `source_dimensions` |
| over 60 frames a second | `source_frame_rate` |
| longer than the preset's maximum duration (§7.1) | `source_too_long` |
| short video class: a source above 1080p, whatever its length (§11 A7) | `needs_long_class` |
| short class: longer than the class's granted duration (§7.1). The message says to resubmit with `"class": "long"` | `needs_long_class` |
| longer than the allowance granted to this job (§7.3) | `allowance_exceeded` |
| probe fails or exceeds 60 s | `unreadable` |

**The command.** ffmpeg and ffprobe are child processes with a fixed input
path, never the tenant's key: `-nostdin`, `-protocol_whitelist file`, the
demuxer forced, a decoder allow-list matching the table, only the chosen
streams mapped, and `-t` at the duration the job was granted. The deadline
container, not the handler, is what ends a run that overstays (§5.5).

**Collecting outputs.** The handler touches the output directory only after
the child and every descendant are dead. It opens the three expected names
relative to a directory descriptor it holds, refuses any symlink, any path
leaving the directory and anything that is not a regular file with one link,
checks each size against a bound, and uploads from the open descriptors. This
is defence in depth: the child shares the container with the handler.

**What a compromised ffmpeg can reach (paul R-F).** Assume it can read the
handler's memory. It then holds this execution's five transfers: one tenant's
one source, three output keys nobody else will ever use, and this execution's
result object. It can reach S3 only through the endpoint, as the conversion
role's presigned requests. The registry and logs endpoints admit only the task
execution role, which it does not hold, so credentials smuggled in with the
source open nothing **(astra R4-1)**. It has no credentials of the platform's,
no route or name resolution beyond the three AWS services, no console, no
other box, no later execution to wait for, and no more time than the job's
deadline plus the stop grace, short of escaping its container inside the
task's microVM **(astra R5-1)**. Its worst outcome is bad output and a false
result for the one job whose input attacked it, and so a wrong length in the
charge for that job, which is by its source's length (§7.3, A2, A11).

## 7. Limits, metering and sizing

### 7.1 Classes, task sizes and per-file maximums (paul R-X, R-K)

Every execution must finish inside the one-hour grant, so the per-file
maximum is what the largest task converts in that window. A **class** fixes
the task size, the deadline and the granted duration before anything is known
about the source but its size **(astra R6-4)**.

| Preset | Class | Picked when | Task | Deadline | Granted duration |
|---|---|---|---|---|---|
| `video-720p` | short | source up to 1 GiB, class not given | 4 vCPU, 8 GB | 15 min | 10 min |
| `video-720p` | long | larger source, or `"class": "long"` | 16 vCPU, 32 GB | 50 min | the video maximum |
| `audio-aac` | short | source up to 256 MiB, class not given | 1 vCPU, 2 GB | 10 min | 2 hours |
| `audio-aac` | long | larger source, or `"class": "long"` | 2 vCPU, 4 GB | 50 min | the audio maximum |

A short job whose source turns out longer than its granted duration, or a
short video job whose source is above 1080p (§11 A7), exits at
the probe with `needs_long_class`, and the app submits it again with
`"class": "long"`: a new job, since requeue was cut. Ephemeral storage is 20
GiB, or the source size plus 8 GiB when that is more.

**Maximums (the spike's values, §11 A7, and three hours of SDR, A9;
estimates before them).**

| | `video-720p` | `audio-aac` |
|---|---|---|
| Duration, sources up to 1080p (video: SDR, A9) | 3 hours | 8 hours |
| Duration, HDR sources up to 1080p (A7) | 75 minutes | |
| Duration, sources above 1080p | 30 minutes | |
| Source size | 40 GiB | 10 GiB |
| Dimensions, frame rate | 3840x2160, 60 | |

4K HDR is the slow case: decoding and tone-mapping may hold it well under 30
minutes, and the spike decides whether it gets its own figure or a refusal.
Audio encodes far faster than real time, so its maximum stays long. All are
settings (`CARLOS_MEDIA_LIMITS`). The source is probed after it is
downloaded, so refusing a large file by duration costs the minutes its
download took.

### 7.2 Fair use (every deployment)

**(my call on the numbers.)**

- **Dispatch capacity is per class (astra R3-3, R6-4):** at most 6 short and
  2 long tasks in the deployment, and 2 short and 1 long per account, each
  counted as rows with a dispatched execution and `task_stopped` false. A row
  frees its place only when ECS confirms its task stopped. The pass picks the
  next row for each class separately, so an account's waiting long row never
  hides its eligible short row, and film never queues a clip.
- Per account: 20 queued or running (429); 30 submissions a minute, burst 10
  (429). Deployment-wide, at most 200 queued: 503.

The console's `allowWrite` limit does not apply, as for PDF.

### 7.3 The allowance, the grant and the reservation (paul R-X)

**The allowance.** A new `plans.Limits` field, `MediaMinutesMonth`
(`media_minutes_month`), handled exactly as `pdf_renders_month`: monthly, a
warning at the limit, a 402 from `capCopy` at twice the limit, ops accounts
exempt, zero meaning no limit, a new `capID`. A deployment with no catalog
uses one per-account figure from `CARLOS_MEDIA_LIMITS` in its place.

**What is charged.** Every figure is in allowance minutes and is a query over
`media_jobs`. `w` is the preset's weight: `video-720p` 1, `audio-aac` 0.1
**(paul R-A, decision 7)**. Since §11 A7, video above 1080p weighs 2: a
settled row is charged at the weight its probe measured, and a running long
video row is reserved at 2.

- A `done` job: `w` times its source duration.
- Any other settled execution: `w` times its engine time. `charged_ms` is
  ECS's runtime, recorded as it was and never capped.
- A running execution: its **reservation**, `w × max(granted duration,
  deadline + stop grace)`, the most it can cost whether it succeeds or fails
  **(astra R6-3)**.

**Dispatch (astra R6-3).** In the dispatch transaction the console computes
`R`: twice the limit, less everything charged and reserved for the account
this UTC month. It then sets, in minutes:

- granted duration = the smaller of the class's granted duration and `R/w`;
- deadline = the smaller of the class's deadline and `R/w` less the stop
  grace.

Both are at most `R/w`, so the reservation is at most `R`, and it is written
in the same transaction. Two rows dispatched together therefore cannot spend
the same allowance. If the deadline would be under 3 minutes, the row waits
while the account has another execution running, and otherwise fails
`allowance_exceeded`, uncharged.

**At the probe**, a source longer than the granted duration exits before
encoding: `needs_long_class` when the class's own figure was the limit,
`allowance_exceeded` when the allowance was. It is charged the minutes used
so far. A job that overruns its deadline is stopped by the deadline container
and fails `deadline_exceeded`.

Proposed plan values (decision 6): Free 30, Personal 600, Community 1,200,
Business 12,000 video minutes a month, and a **media pack** of 1,000 minutes.
Outputs count as the tenant's storage (roadmap ruling 6).

### 7.4 Cost and the spike

All figures here are **estimates** from before the spike. Its measured
values are in §11 A7 and the spike report.

- **Time.** A task takes 30 to 60 seconds to start. A three-minute 1080p30
  phone clip then converts in 30 to 90 seconds on 4 vCPUs. On 16 vCPUs,
  1080p video is assumed to run at three to five times real time and 4K at
  about real time. Audio runs at twenty times real time or better.
- **Cost.** About 0.003 US dollars a minute for the short video task, 0.011
  for the long one, and under 0.001 for audio **(unverified)**. Under a cent
  for a clip, about half a dollar for a two-hour film, under a cent for an
  hour of audio; at most about half a cent per video minute of allowance.
  Fixed: the three interface endpoints, about 24 dollars a month, or about
  16 without logs. The reaper's runs cost cents. Nothing else while idle.

**The spike precedes the build** (decision 1). On a dev cluster it shows:

1. start time, wall time and peak memory for each row of §7.1's class table
   at two or three x264 presets, for phone clips, an hour of 1080p and
   twenty minutes of 4K and of 4K HDR, and for hours of audio; from these it
   sets the per-file maximums, including whether Fargate offers 16 arm64
   vCPUs **(unverified)**;
2. whether tone-mapping fits; if not, HDR is refused with a named error;
3. the isolation and credential claims of §5.5: no credential from the
   environment, the credentials endpoint, the metadata endpoints or the
   instance metadata address; no name resolved and no host reached outside
   the allowed three; nothing shared between two tasks;
4. the activation gates of §5.5: all four endpoints refuse an unrelated
   account's credentials; `codec` does not start before `deadline` is
   running, nor at all when `deadline` fails to start; and the deadline
   container ends a task whose `codec` ignores every signal and tries to
   signal or kill the timer, with the console stopped;
5. that the override payload fits, that size and storage can be set per run,
   and the two store behaviours of §5.4;
6. a 30 GiB source: download with a forced reconnect, conversion and upload
   inside the hour, and a reconnect after the grant expires ending
   `failed`/`grant_expired` through the exit code alone, with ECS runtime
   charged and partial outputs cleaned up; and a task held in `PENDING`
   until its grant has expired stopping without converting (astra R7-1,
   R7-2);
7. whether the single fragmented MP4 plays and seeks progressively in Safari
   on iOS and macOS, Chrome and Firefox, for video and for audio, and the
   playlists in Safari and a JavaScript HLS player. If progressive playback
   fails anywhere, the fallback is a second, ordinary faststart MP4, and G2
   is amended.

## 8. Provider boundary

**Core, no cloud API:** the door, the job row and its transitions, the pass,
limits, metering, the preset, the handler, the image, and three seams with
in-memory fakes: an engine (start a task, read its state and times, stop it),
a per-execution grant ("presign for this store") and bucket upload
configuration.

**AWS adapter:** ECS `RunTask`, `DescribeTasks` and `StopTask`; STS
`AssumeRole`; the `media-engine` module; and the provenance, CORS and
lifecycle calls with their console grants, behind a `region-host` switch
(`store_conversion`, off by default like `store_scanning`).

**A deployment without AWS** has no object stores today (§3). When a
MinIO-compatible backend arrives, its engine runs the same image as a
one-shot container on a box the console can reach, with the equivalent
sandbox: a fresh container per execution, no credentials, size-limited
scratch, memory and time limits, and a network that reaches only the store.
Its hard deadline is the runner's own timeout on that container, such as
systemd's `RuntimeMaxSec`, in place of the deadline container.

## 9. Rollout and acceptance gates

Rule 5 (no dormant feature): the code merges with the module, and the door is
live wherever `CARLOS_MEDIA_ENGINE` is set.

0. **Spike** (§7.4), in dev, under decision 1. Its report amends this spec
   where the numbers disagree.
1. **Simulation** (§5.3), then the door, pass, handler, module, uploads verbs
   and docs. Release.
2. **Dev:** apply `media-engine` and `store_conversion`, set
   `CARLOS_MEDIA_ENGINE`, run every drill.
3. **Flagship:** the same, with Paul's scoped approval (AGENTS.md).

**Drills, attacks first:**

- A source tagged infected is refused at the door in a store with enforcement
  **off**; one tagged between submission and dispatch fails at the download.
- A token for another app or account, and a key under `derived/`, are
  refused. A store adopted under the minted name, one with SSE-KMS and one
  with a foreign lifecycle rule are each refused `store_unverified`.
- From inside a task: no credential anywhere; no name resolves but the
  allowed three; no connection to the internet, the console or another box;
  an unsigned S3 request and one signed by another principal are refused at
  the endpoint.
- A playlist-style file naming `http://169.254.169.254/` and a local path
  makes no request and reads no file. A truncated file, a lying duration, a
  decompression bomb and a fuzzed corpus each end in a named error.
- A test child that fills the task's storage, or writes a hundred thousand
  small files, fails its own job only. One that leaves a symlink, a hard
  link, a FIFO and an oversized file under the output names uploads nothing.
- A source rewritten between submission and dispatch ends `source_changed`. A
  second PUT to a committed output key is refused.
- The console killed while four tasks run: on restart no fifth task starts
  until one is confirmed stopped, and each job completes and is charged ECS's
  times.
- A task with a bad image digest fails to start twice and the job ends
  `engine_unavailable`, uncharged; so does a `RunTask` the service rejects,
  tested separately from an ambiguous transport error, which takes the
  recovery path.
- With the console stopped, a task whose `codec` container ignores every
  signal and tries to signal or kill the timer is ended by the deadline
  container within the deadline plus the stop grace **(astra R5-1)**.
- From inside a task, requests signed with an unrelated account's
  credentials are refused at the S3, registry API, registry Docker and logs
  endpoints.
- The console killed after `RunTask` and before the ARN is saved, with the
  task finishing before the restart: the job completes and is charged ECS's
  times.
- Store destroy with a task running is refused until the task has stopped;
  after destroy and recreate, the same key and bytes make a new job.
- An app purged with one job queued and one running: both are retired, the
  task stopped, charged and cleaned; a new app of that name sees neither.
- A task whose `deadline` container is made to start late does not run
  `codec` until it has; one whose `deadline` cannot start never runs `codec`.
  A task definition revision without the start dependency, or with another
  stop timeout, is refused at dispatch **(astra R6-1)**.
- An account with 10 minutes of allowance left submits a one-hour video: it
  exits `allowance_exceeded` at the probe. An account with 20 minutes left
  that submits a long audio file and a video together is never reserved or
  charged past 20 **(astra R6-3)**. A source over the size maximum, one over
  the duration maximum and an account at twice its limit are each refused.
- A 20-minute video under 1 GiB submitted without a class exits
  `needs_long_class`; resubmitted with `"class": "long"` it converts as a new
  job. With both long places taken, a clip still starts at once, including
  for an account whose own long job is waiting **(astra R6-4)**.
- A 20 GiB source uploaded in parts converts inside the hour. A WebM voice
  recording, an MP3, a WAV and the audio track of a video each convert with
  `audio-aac` and yield 1,000 peaks. Each output either measures -16 LUFS
  within a tolerance, or is quieter with its true peak at -1.5 dBTP; none
  exceeds that peak, and none has a narrower loudness range than its source.
  A silent file converts to silence **(astra R6-5)**.

**Then playback:** a two-minute 1080p phone clip, uploaded from a browser on
`shop.example.com`, plays from `video.mp4` reached through a redirect to a
presigned GET in Safari on iOS, Chrome and Firefox, and from `video.m3u8`
proxied on the app's origin in Safari and a JavaScript HLS player, within a
time the spike sets (expected under two minutes, task start included). A
browser voice recording converted with `audio-aac` plays from `audio.mp4` and
`audio.m3u8` the same way. Repeating a submission returns the same job and
converts nothing.

## 10. Left to the builder

The table's schema; how a deployment copies the image into its repository;
the ffmpeg arguments and process handling, as long as §6 and its drills hold;
the override payload's encoding; module variable names, following `pdf-host`.
Guards that matter beyond the simulation: every §5.2 refusal happens before a
row is written; the task never sees a job id, an account or an app name; a
result for a row that is retired or no longer `running` with that execution
id is dropped.

## 11. Amendments

**This spec, after approval (Paul, 2026-11-16, from plan review round 2):**

- **A1, host-claim consoles.** G1 and decision 10 exclude consoles running
  host-claim mode (`CARLOS_HOST_CLAIM`). There, the door and
  `carlos store uploads` refuse with their own named error until the
  claims cleanup removes that mode. No live console runs it today.
- **A3, no "minted" shortcut; the incarnation lives on the bucket** (Paul,
  2026-11-17, from Task 3's review under stopping rule 2). Every store,
  whether the platform created its bucket or not, passes the §5.2
  verification on first use; recorded "minted" provenance is dropped. The
  first verification writes a platform tag carrying a fresh random
  incarnation onto the bucket itself and records it. Every submission and
  every dispatch reads the tag back: a bucket with no tag, or a tag that
  differs from the record, is verified again and gets a fresh incarnation,
  so a recreated bucket can never inherit an old identity whatever state
  the records were left in. Tenants cannot write bucket tags (the store
  user's policy is object-level only).
- **A4, the platform owns a verified store's browser-upload settings**
  (Paul, 2026-11-17, from Task 9's review under stopping rule 2). The
  one-time verification (§5.2, A3) already refuses a bucket carrying CORS or
  lifecycle rules the platform did not write. After it, the platform owns
  that store's CORS rule and its multipart-abort lifecycle rule outright:
  `carlos store uploads enable` writes them and `disable` removes them, with
  no per-write ownership proof and no pending-intent recovery. An
  operator's hand edit to those settings on a platform store is overwritten
  by the next enable or disable; the docs say so. The recorded hashes stay
  only so a later re-verification can tell the platform's rules from a
  hand edit.
- **A2, done-job charges stay by duration.** A done job is charged
  `w × source duration` as §7.3 says. The reported duration must lie
  between 0 and the job's granted duration, or the execution fails as
  invalid output. The residual risk is stated, not mitigated: a tenant
  who compromises the codec in their own job can under-report a duration
  within that range and pay less for that job. It gains them nothing
  beyond the charge, and every other bound holds.


**Media roadmap:**

- **Stage 3, single rendition:** replaced by this design. Kept: a polled
  result and eligibility by region. Changed: the door's path and verb; every
  source re-encoded to a 720p cap; one poster; job state in the console's
  database, not under the app's bucket prefix. Its audio product (a waveform
  and the duration) is included as `audio-aac` **(paul R-A)**; the ladder
  and live streaming stay later stages.
- **Ruling 7 moves (paul R-F):** the worker is a Fargate task per execution,
  not `carlos-media.service` on the Ireland `t4g.medium`.
- **§3's codec-helper rule** (a hardened systemd scope, no network) is met
  differently: the task is the scope and the network reaches only the store.
  Ruling 10 stands: ffmpeg is a separate process outside the Go tree.
- **Ruling 11 moves:** the single rendition does not wait for stage 1.
- **Ruling 6 is kept in part:** outputs land under `derived/` in the tenant's
  bucket as its storage; removing them with the source is the app's duty.
- **The fence:** per-execution grants and keys and a commit in the console's
  database replace the media bucket policy and stage 1's publication fence
  for this product. Stage 1 still owns the fence for what it serves, and
  must read `media_jobs`.
- **Stage 5:** bucket CORS moves to `carlos store uploads enable`, and a cap
  applies from the first job. §9's stage 3 gate is replaced by §9 here.

**Object storage:** the console reads tenant data only for scanning
(`infra/modules/region-host/main.tf:847-851`). Conversion is a second,
switched exception through the conversion role: a HEAD of the source and of
the outputs. Store destroy gains the refusal of §5.3.
- **A5, a launch never seen to run is not charged** (whole-branch review,
  2026-11-19; Paul chose option A). Two rules override §5.3 where they
  differ.
  - **A definite non-launch is released at once.** When the grant fails, or
    `RunTask` is never called, or `RunTask` refuses the request, no task
    exists. The row goes back to `queued` (or fails as §5.3 says),
    uncharged, and its place is freed. The write runs on its own short
    deadline, apart from the pass, so a shutdown cannot leave the row
    holding its place. When the launch stops because the console is
    shutting down, during the grant or before `RunTask`, it does not count
    against the row's one retry.
  - **An ambiguous launch waits for its bound.** A row whose `RunTask`
    answer was lost, or whose console stopped between dispatch and
    `RunTask`, keeps its execution id, its place, its reservation and its
    cleanup duty until `dispatched_at` + `deadline_s` + the 30-second stop
    grace + ECS's record retention. Recovery saves the task's ARN whenever
    ECS lists it. An empty answer from ECS is never taken as proof that no
    task ran: its lists are eventually consistent, and a task can be
    created after the call that asked for it has failed. Past the bound,
    the row fails `engine_lost` as before, and its outputs under that
    execution are cleaned up as before. What changes is the charge: if no
    task was ever seen for that execution (the row has no task ARN when it
    settles), it is charged nothing. A row that had a task ARN is charged
    its full bound, as before. I3 is amended to match: the one
    undercharge it allows is a task that ran without ever being seen.
- **A6, a cloud failure at boot is retried** (whole-branch review,
  2026-11-19). When the console's settings are valid but the cloud does
  not answer at boot, the console starts with conversion off and retries
  the wiring in the background, from 10 seconds doubling to 10 minutes,
  then starts the pass as a normal boot would. Rows already running are
  tracked again without a restart. Settings errors still stop the boot. A
  settings error found only on a retry, once the console is already up,
  leaves conversion off and is logged once.
- **A7, spike values and above-1080p minutes** (spike 2026-11-20; Paul
  chose option A). The dev spike measured the engine on Fargate arm64:
  `docs/superpowers/reviews/2026-11-16-media-conversion-spike.md`, its
  "Values for plans 2 and 3" table and its "Spec amendments" 1 to 3.
  Where these values differ from §6, §7.1, §7.3, §7.4 or decision 6, they
  override them.
  - **Preset.** x264 encodes at `medium`, the slowest preset that runs at
    least 3 times real time on long-class 1080p (`veryfast` 10.35,
    `faster` 5.65, `medium` 5.85). The CRF stays 23.
  - **HDR maximum.** 1080p HDR converts at 2.71 times real time on the
    long class, against 5.85 for SDR. The plan's rule (the class's 40
    minutes less a 31.7 s start and a 40 GiB download at 95.3 MB/s, times
    the speed) gives 86.6 minutes, so HDR video up to 1080p converts up to
    75 minutes (`video_max_hdr`, held to `video_max`). SDR up to 1080p
    keeps 2 hours, and above 1080p keeps 30 minutes whatever the
    transfer. The probe already tells HDR from `color_transfer` and Dolby
    Vision side data. The result's source facts now carry `hdr`, so the
    console's `source_too_long` message names the HDR maximum.
  - **Short-class ceiling.** At 4 vCPU the short video class converts 4K
    HDR at 0.27 times real time and 4K SDR at 0.71, so not even 5 minutes
    of 4K HDR fits its budget. Only the long video class takes a source
    above 1080p. On the short class the codec answers `needs_long_class`
    for one, after `source_too_long` and before the granted duration,
    through the payload's `Above1080pNeedsLong`, and the console's message
    names the picture size rather than a length. Up to 1080p the short
    class still converts 10 minutes.
  - **Weights (Paul's option A, 2026-11-20).** A minute of video above
    1080p counts twice against the allowance: video up to 1080p 1, above
    1080p 2, audio 0.1 (in tenths 10, 20 and 1). One minute of 4K HDR costs
    about 1 cent of engine time (0.98 cents on the long class at `medium`,
    1.07 on the short), against decision 6's 0.6. 1080p SDR costs about
    0.2 cents, 1080p HDR 0.27 to 0.43, 4K SDR 0.36 to 0.46. The weight
    applies everywhere the allowance is read:
    - **Charge.** A settled row is charged at the weight of the source
      its probe measured, from the dimensions in a result the console
      parsed, and stores it as `weight_tenths` in the transaction that
      settles it. Above 1080p counts only on the long video class. A row
      that settles with no source facts read (no result, retired before
      its result was read, or `engine_lost`) is charged at the weight up
      to 1080p.
    - **Reservation.** Before the probe nothing is known of the picture,
      so a long video row is reserved, and its grant and deadline fitted,
      at weight 2; a short video row at 1, as it never converts a source
      above 1080p; audio at 0.1. A charge weight is never above its
      class's reservation weight, so §7.3's bound still holds: a row's
      reservation is the most it can cost. Near twice its limit, an
      account's long video job is therefore granted half the minutes it
      would get at weight 1.
    - **Door and metering.** The 402 at twice the limit, the hourly cap
      measure, the billing page and the notices all read the same
      weighted figure.
    - **Residual, as A2.** A tenant who compromises the codec in its own
      job can report its source as 1080p or less and pay weight 1 for that
      job. It gains nothing else, and every other bound holds.
  - **Mixed versions.** The payload gains `hl` and `dr` and the result
    gains `hdr`, and both sides decode strictly, so an older image
    refuses a newer console's video payloads and an older console
    refuses a newer image's HDR results. No deployment runs the engine
    yet; console and image are rolled together from the release that
    carries A7 (plan 3: every release builds the image), and a newer
    console reads an older image's results.
  - **Unchanged by the spike:** `video_bytes` 40 GiB, `video_max_hi` 30
    minutes, `audio_max` 8 hours, `audio_bytes` 10 GiB, the class rows,
    `codecHeadroomDB` 0.5, `refuseDolbyVision5` false (no profile 5 sample
    was supplied), `EngineRecordRetention` 1 hour, `MaxOverrideBytes`
    8,192.
  - **Still open from the report:** the HDR colours and the playback
    matrix wait on Paul's Safari checks. ECS records a task STOPPED 23 to
    35 s after its last container dies, so a charge read from `stoppedAt`
    can pass a row's full bound by that much; that is plan 2's to settle,
    not this amendment's.
- **A8, cleanup outlasts the transfers** (dev drills R4, findings F1 and
  F2: `docs/superpowers/reviews/2026-11-16-media-conversion-dev-drills.md`
  on branch `media-conversion-dev-drills`). The deployment bucket is
  versioned. A plain delete of `media-results/<execution>.json` only puts
  a delete marker on top, so every result lived on as a noncurrent version
  (F2). A create-only PUT succeeds over a delete marker, so a result
  transfer read from a stopped task's overrides recreated the object after
  cleanup, at any size, and nothing removed it (F1). §5.3's "cleanup runs
  only after the task is confirmed stopped, so nothing is still writing"
  overlooked the transfers, which outlive the task. The invariant: once
  the grant bound has passed, no request can begin that creates an
  execution's result or outputs, and cleanup then deletes every version
  of them. Four rules override §5.3 and §5.4 where they differ.
  - **Cleanup waits for the grant.** A row whose task stopped is cleaned
    at the later of when the stop is seen and its grant bound,
    `dispatched_at` + `GrantLifetime` + `GrantMintSlack`. Launch already
    refuses a grant that expires after that bound, so from it every
    transfer of the execution is refused. `engine_lost` rows already used
    it. A result or a failed row's outputs therefore stay up to about
    65 minutes after the job ends. The result PUT's own expiry is not
    shortened: all five transfers share one `X-Amz-Expires` in the
    payload, and the codec and the `deadline` container read one expiry,
    so a separate expiry needs a payload version. It would not close the
    gap either: a task that ends early would still leave its transfer
    live until that expiry.
  - **Every sent execution keeps a cleanup duty.** Once `RunTask` has been
    called for an execution, its transfers are out of the console: in the
    task's overrides when a task was created, and in the account's audit
    trail either way (§5.5). So "never started" and "launch rejected"
    after `RunTask` no longer mean "nothing to clean". A row that fails
    keeps its execution with `cleanup_due` at the grant bound. A row that
    goes back to queued, and so gives the execution up, keeps its duty in
    two columns, `prior_execution` and `prior_cleanup_due`, which cleanup
    carries out like a failed row's (the result and the three outputs)
    and which `Prune` waits for. A row goes back to queued after a strike
    at most once, so it never holds two such duties. A launch that never
    called `RunTask` sent nothing and keeps no duty.
  - **Cleanup deletes every version.** The console lists the result key's
    versions with the exact key as the prefix, and deletes by version id
    every version and delete marker whose key is exactly that key. Its
    role gains `s3:ListBucketVersions` on the deployment bucket, held to
    `s3:prefix` `media-results/*`, and `s3:DeleteObjectVersion` on
    `media-results/*` only (`infra/modules/media-engine`, the console's
    customer-managed policy). Apply that module change before a console
    with this amendment rolls; until then each due cleanup is refused and
    retried every pass.
  - **A lifecycle backstop for results.** The deployment bucket's
    lifecycle makes every object under `media-results/` eligible for
    expiration a day after it is written, each noncurrent version a day
    after it becomes noncurrent, and removes expired delete markers
    (`infra/modules/deployment-buckets`). S3 rounds eligibility up to the
    next midnight UTC and removes objects asynchronously after that, so
    the rules bound nothing to the hour; they make sure a result nothing
    else removes does not stay for good. The console reads a result only
    while the task runs (A11) or ECS still has the stopped task's record,
    well under a day.
  - **What remains.** S3 checks a presigned request's expiry when the
    request begins, so a PUT begun just before the grant bound can
    complete after the cleanup, however long it takes to send. A result
    it creates is removed by the lifecycle rules. An output it creates
    stays in the tenant's bucket under that execution's prefix, under
    `derived/`, where the app's own credentials may write anyway (§5.3,
    `checkOutputs`), and no rule of ours reaches. S3 offers no way to
    refuse such a completion; closing it would need a platform rule on
    tenant buckets or a sweep of `derived/`, both outside this amendment.
- **A9, three hours of SDR video** (Paul, 2026-11-25). LiveKit Cloud
  records up to 3 hours per file, so `video_max` (SDR sources up to
  1080p) rises from 2 hours to 3. `video_max_hdr` stays 75 minutes,
  `video_max_hi` 30 minutes, and the deadline (50 minutes), the grant
  (one hour, R-K), the classes and `video_bytes` (40 GiB) are unchanged.
  Where this differs from §5.1, §7.1, A7 or decision 5, it overrides
  them.
  - **The fit, by plan 1 Task 5 Step 4's rule.** `D = (40 min - t_start -
    S/B) x v`, rounded down to 15 minutes, with the spike's `t_start`
    31.7 s (p95), `B` 95.3 MB/s (p5) and `S` 40 GiB, so the download is
    450.7 s and 1,917.6 s remain for the encode. The spike has two
    long-class 1080p SDR runs at `medium`: the 1-hour source at 5.85
    times real time and the 30 GiB, 1 h 43 min source at 5.42. At 5.85, D
    is 187.0 minutes, which rounds down to 180: 3 hours fit, with no
    15-minute step to spare. At 5.42, D is 173.2 minutes, which rounds
    down to 165: 3 hours do not fit the 40-minute rule, by one step.
  - **The whole run against the deadline and the grant** (Astra round 1,
    P2-1 and P2-2). The rule counts only the start, the download and the
    encode; its 10 minutes below the deadline are the margin for the rest.
    The whole run, timed from the `deadline` container's start, which the
    codec's `START` dependency puts first, is: the 450.7 s download, the
    probe at its own 60 s bound (§6), the encode, the media file's upload
    at the output ceiling (2,500 kbit/s of video and 128 kbit/s of audio
    for 3 hours is 3.55 GB, sent at `B`: 37.2 s; the spike sent 1.66 GB
    in 14.5 s), and 30 s for the poster, the playlist and the three small
    PUTs (the poster took at most 0.9 s in the spike, and the others are
    kilobytes). At 5.42 that is 2,570.5 s, or 42.8 minutes; at 5.85, 40.4
    minutes. The window is the `deadline` container's sleep
    (`media.DeadlineSleep`): the class's 50 minutes held to `MaxDeadline`,
    or the grant's expiry less the 30 s stop grace if that comes first.
    The grant is minted before `RunTask`; with at most 60 s for the
    presign and `RunTask` calls (their call bounds) and the 31.7 s start,
    which includes the image pull, the expiry less the grace falls 58.0
    minutes after the container starts, so the 50-minute deadline is the
    one that binds. The slower run ends 7.2 minutes inside it, and 44.4
    minutes after the mint (44.9 with the stop grace) against the one-hour
    grant. `GrantMintSlack` bounds how long after dispatch the grant may
    be minted, not the grant's own hour, so it takes nothing from the
    window. So 3 hours end inside the deadline and the grant on both runs,
    and inside the plan's 40-minute rule only on the faster one.
    `TestDefaultMaximumsFitTheLongClass` checks the rule and this window
    for each default maximum, through `DeadlineSleep` and `MaxDeadline`,
    and shows that a 40-minute deadline cap or a 42-minute grant would
    refuse 3 hours.
  - **The binding term is the 40 GiB size limit.** The download of `S` is
    7.5 minutes of the 40. At 5.42 the rule reaches 3 hours for sources up
    to 33.3 GiB (30 GiB in 5 GiB steps), and every 3-hour source smaller
    than that fits the rule on either run. A 40 GiB, 3-hour source is
    about 32 Mbit/s, far above a 720p room composite from LiveKit, whose
    download takes well under a minute. `video_bytes` stays 40 GiB; an
    operator who wants the rule to hold on the slower run for every
    admitted source can set it to 30 GiB.
  - **What a slow host costs.** The spike saw one short-class cell vary
    by up to 45 % between Fargate hosts, and each long-class cell ran
    once. By the whole-run estimate above, 3 hours of SDR miss the
    deadline below about 4.46 times real time with a 40 GiB source, and
    below about 3.82 with a 4 GB one. These are estimates from one run of
    each long cell, not measurements. A
    run that misses it fails `deadline_exceeded` and is charged its
    engine time, about 50.5 minutes at weight 1, as any overrun is.
  - **Outputs and storage.** 3 hours at the ceiling is 3.55 GB, under the
    5 GB of one PUT (`output_too_large` is unchanged); the playlist has
    about 2,700 entries, far under its 4 MiB bound; ephemeral storage
    (the source plus 8 GiB, at least 20 GiB) holds the output.
  - **Billing and the reservation.** A long video row is still reserved
    at weight 2 before its probe (A7), so a 3-hour grant holds `2 x
    max(180, 50.5)` = 360 allowance minutes while it runs, where 2 hours
    held 240. A done 3-hour SDR job up to 1080p is charged 180. The
    dispatch fit (§7.3) already grants `min(3 h, R/2)` and fits the
    deadline to `R/2` less the stop grace, so an account needs 360
    minutes free below twice its limit for the full 3 hours (a limit of
    180 with nothing used is exactly enough). With less, the allowance
    grants less and a longer source exits `allowance_exceeded` at the
    probe, charged the minutes used so far. On the proposed plans, Free
    (30) is granted at most 30 minutes, as before, and Personal (600)
    the full 3 hours while 360 of its 1,200 remain. The door's 402 reads
    settled charges at twice the limit and is unchanged. An `engine_lost`
    row is still charged its full bound, `deadline_s` plus the stop
    grace. None of this needs a code change; the simulation's I8 gains
    grant checks (a row's grant and deadline within its class's figures,
    a done row's source no longer than its grant, and each Run's payload
    carrying the row's grant and the deployment's maximums) and a
    3-hour witness.
  - **Mixed versions and settings.** The maximum travels in the payload's
    existing `d` field and the codec enforces whatever it is sent, so no
    payload version changes: an older image converts 3 hours from a newer
    console, and an older console keeps sending 2 hours. A deployment
    that sets `video_max` in `CARLOS_MEDIA_LIMITS` keeps its own value.
  - **Open: a recording stopped at LiveKit's limit (unverified).** The
    probe refuses a source 1 ms over the maximum. A room composite that
    LiveKit ends at its 3-hour limit (`EGRESS_LIMIT_REACHED`) may report a
    container duration a little over 3 hours, and would then be refused
    `source_too_long`. One real recording run to the limit settles it.
    If it runs over, the remedy is a small margin on `video_max` (the
    unrounded rule at 5.85 allows 187 minutes), which is Paul's call; the
    LiveKit page does not promise that a file at the limit converts.
  - **Review.** Astra round 1 of 3 (brief
    `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-media-three-hour-sdr.md`,
    findings `CODEX-FINDINGS-media-three-hour-sdr.md` beside it): READY
    AFTER FIXES, no P1, two P2s in one fault family, the execution
    window's accounting. P2-1 (the run omitted the probe and the small
    outputs, and mixed clock origins) and P2-2 (the fit test ignored
    `MaxDeadline` and the grant's expiry) are fixed above and in the
    test, without another round (stopping rule 1). It found the census
    clean and judged the open LiveKit point not blocking.

- **A11. A job is `done` when its files are, not when its machine is**
  (2026-12-24; Paul's go to build). It changes §5.3's transitions, I1 and I2,
  and adds I10.
  - **Why.** Measured on dev with v0.70.0 and a 4-minute 1080p source: the
    codec ended at 15:05:25.7, ECS showed its containers stopped about 10 s
    later, and gave the task a stop time only at 15:05:49.5, 24 s after the
    codec. With the 5-second pass and a 3-second poll the app waited about
    28 s for files that were already in its store.
  - **The rule.** The codec writes its result object last, after every output
    and before it exits. So each pass reads the result of every running,
    unretired row whose task has started and not stopped. When it parses,
    reports success and passes the checks a stopped row's result passes (a
    source no longer than the grant, each output there with the reported size
    and ETag), the row becomes `done`. Nothing else about it moves: its place,
    its reservation, its cleanup and any teardown of its store wait for
    `task_stopped`, as before.
  - **Settling.** When ECS reports the stop, or its record is past retention,
    one more transaction writes `charged_ms`, `settled`, `task_stopped`,
    `ended_at` and `cleanup_due`. A `done` row is charged by its source's
    length (§7.3), which is known when it finishes, so no charge changes; it
    lands in the month the task stopped, as before.
  - **What the task does afterwards does not matter.** A bad exit or the
    deadline after a checked result leaves the row `done` (I10). Before A11
    such a row failed, and it still does when no pass saw the result before
    the stop; widening `done` to those exits is a separate decision.
  - **Exit 0 no longer backs up a result.** Whoever holds an execution's
    transfers (a compromised codec, or a principal that may describe its
    task) could write three outputs and a success result while the encode
    runs, reporting any length up to the grant, and the row would be `done`
    and charged by it even if the codec then failed. Before A11 that exit
    failed the row, charged at its runtime. It is the under-reporting A2
    accepts, by the same holders, for that one job. The app cannot do it: it
    has no write to the results bucket.
  - **Failures still wait for the stop.** Their code can come from the exit
    codes, which only a stopped task has. No result yet is the ordinary
    answer while a task runs, and is not logged.
  - **Teardowns.** Retire's first phase now marks every unsettled row, so a
    row finished early is retired with the running ones, its task is stopped,
    and it stays `done`. Without that, a reaped account whose only live row
    had finished early would hold no retired row, and `retireGone` finds an
    account only by one. The cost: if a teardown is refused for that row and
    then given up, the job's GET answers 404 and a repeat POST 409
    `store_changed`, though its files remain, until the row is pruned 90
    days later. A running job's row already does the same.
  - **Counts.** `system media status` counts such a row as running, since it
    holds a place. The per-account limit on active jobs (§7.2) counts queued
    and running rows, so it frees a few seconds sooner; the places do not.
  - **Cost.** One small GET per running job per pass, and three HEADs once.
    They run after every stopped row has settled, and a results bucket that
    fails to answer ends them for that pass. A HEAD that times out holds the
    pass for its 30 s bound for each finished row, as it already did for a
    stopped one.
  - **Rolling a console back.** A console from before A11 cannot settle a row
    that is `done` with its task unconfirmed: the row would hold its place
    and refuse its store's teardown until a console with A11 runs again. Such
    a row exists for about 30 s after each conversion. Nothing pauses
    dispatch, so go back when `system media status` shows nothing queued or
    running; a row caught by it settles once a console with A11 runs again.
  - **The simulation** gains a codec that writes its result while its task
    runs, followed by a clean exit, a bad one, the deadline, a teardown or a
    record that expires unseen, and checks I10.

## 12. Decisions for Paul

Already ruled: a platform engine, Fargate (R-F), the lifecycle cut (R-C),
audio in and live deferred (R-A), generous per-file limits (R-X), no
standing key (R-K).

1. **The spike.** It needs real files from Paul (4K60 HDR in Dolby Vision or
   HLG, portrait with rotation, variable frame rate, an ordinary 1080p clip,
   an hour or more of video, a browser voice recording); his scoped approval
   to create in the dev account, for its duration, an ECS cluster and task
   definition, an image repository, the engine VPC with its endpoints and
   DNS rule, the reaper and the conversion role; the isolation and
   credential checks and the activation gates of §7.4, the timer drills
   among them; and Safari checks on a real iPhone by Paul or on the
   tito-studio Mac. Recommend approving it as the first task.
2. **The engine's network:** a small VPC of its own, which lets a DNS
   allow-list apply and leaves the console's VPC untouched, or a private
   subnet of the console's VPC with no DNS rule. Recommend its own VPC.
3. **No wait for stage 1** (moves ruling 11, narrows ruling 6): ship on the
   app's own bucket and serving, or wait for `kind:media`. Recommend
   shipping.
4. **Authority (ruled in part, R-K).** A conversion role assumed per
   execution from the console's own role, sessions of at most an hour, no
   standing key, and infected sources always refused, even in stores with
   enforcement off. The alternative is the console's own role presigning.
   Recommend the conversion role.
5. **Per-file maximums, provisional until the spike:** video 2 hours up to
   1080p and 30 minutes above it, 40 GiB; audio 8 hours, 10 GiB. They are
   what fits one engine hour on the largest task. Or lower starting values.
   Recommend these as the starting point.
6. **Plan values:** `media_minutes_month` at Free 30, Personal 600,
   Community 1,200, Business 12,000 video minutes, refused at twice the
   limit, plus a media pack of 1,000 minutes. At most about 0.6 cents of
   engine cost per minute **(estimate)**. Or other values, or no pack.
   Recommend these values and the pack.
7. **How audio is counted (new with R-A):** (a) one allowance, with an audio
   minute weighing a tenth of a video minute; (b) a separate
   `audio_minutes_month`. Recommend (a): one number on the plans page, one
   cap and one refusal path, and audio costs well under a tenth of video to
   run.
8. **Browser uploads in scope** as `carlos store uploads`, a member verb, or
   native clients only for now. Recommend in scope.
9. **Always re-encode, HDR tone-mapped, one JPEG poster, audio normalised to
   -16 LUFS**, or add the roadmap's remux path, or make normalisation a
   request option. Recommend as written.
10. **On for every app** with a store and a Service credential, as PDFs
    are, or a per-app switch. Recommend on for every app.
11. **Codec licences.** The engine encodes H.264 and AAC with Debian's
    ffmpeg. Accept that position or have it checked before flagship. A
    question, not a recommendation.
- **A10, how far a video has got** (Paul, 2026-12-24; asked for by
  Woodstar, whose composer could only spin while a video converted). A
  `GET` of a running `video-720p` job answers `"percent"`, 0 to 99: how
  much of the video has been encoded. It is left out until the first 1%
  is encoded (so while the task starts and downloads), for `audio-aac`,
  and whenever nothing says. Where this differs from §5.4, §5.5 or A8, it
  overrides them.
  - **A hint, not state.** ffmpeg's own report (`-progress pipe:1`) gives
    the output time so far; over the duration being converted, that is the
    percentage. The codec PUTs it to `media-results/<execution>.progress.json`
    when it has grown, at most every 3 seconds, so at most 100 times. No
    state, charge, cleanup or error is decided from it. A PUT that fails
    or hangs never delays or fails the job, and three failures in a row
    end the reporting. The console reads at most 64 bytes of it, when an
    app asks, and takes only `{"percent": 0..99}`.
  - **A sixth transfer, the only one that may overwrite.** The session
    policy names the one extra key; the module's roles already cover
    `media-results/*`, so no infrastructure changes. Whoever holds the
    transfer, a compromised codec included, can write that one key until
    the grant expires, any number of times and at any size a PUT allows.
    Every other transfer makes one object at most, so this is the one
    whose total has no bound but the hour: at a sustained 1 Gbit/s,
    about 450 GB. That gives a wrong percentage and noncurrent versions
    kept until the results prefix's lifecycle rules remove them (A8).
    Cleanup does not delete them. Accepted: the cost is small, it is the
    deployment's own bucket, and nothing reads past its first few bytes.
  - **Its own environment variable.** The codec decodes the payload
    strictly, so an image from before this would refuse every job whose
    payload had a new field. The transfer goes in `CARLOS_MEDIA_PROGRESS`,
    which such an image ignores: console and image roll in either order,
    and `percent` appears once both have. Only the presigned query's own
    part is sent, since the overrides are limited to 8,192 characters; the
    URL and the shared parameters follow from the result's transfer.

## 13. Review log

Seven Astra rounds, findings committed unedited beside this file as
`CODEX-FINDINGS-VIDEO.md` and `-R2.md` to `-R7.md`. Every finding was
accepted; none is open by decision. What each round changed:

- **Rounds 1 and 2:** execution ids, immutable per-execution outputs, the
  one-row lifecycle (R-C), store provenance.
- **Round 3:** Lambda could not isolate the codec; Fargate (R-F). Capacity
  counted until ECS confirms a stop; store destroy retires rows.
- **Round 4:** endpoint policies on all four endpoints; recovery without an
  ARN; launch rejection. Its reaper-based deadline did not hold.
- **Round 5:** the deadline moved into the task as an essential container
  (R5-1); the reaper became a backstop.
- **Round 6:** R6-1 a `START` dependency, explicit stop timeouts and a
  dispatch gate (§5.5); R6-2 the caller key, removed by R-K (§5.4); R6-3
  reservations fitted to the allowance in the dispatch transaction (§7.3);
  R6-4 classes fixed before the probe, with separate capacity (§7.1, §7.2);
  R6-5 the peak ceiling takes precedence over the loudness target (§5.1).

- **Round 7:** no P1, so review stopped (stopping rule 1). Its two P2s
  were applied without a further round: R7-1 the deadline container also
  stops at the grant's absolute expiry (§5.5); R7-2 `grant_expired` is
  reported by a reserved exit code when the result PUT has expired (§5.3,
  §6).

**Rulings:** R-C, R-F, R-A, R-X and R-K (§4).

**Findings not accepted:** none.
