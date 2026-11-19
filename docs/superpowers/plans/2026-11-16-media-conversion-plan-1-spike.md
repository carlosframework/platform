# Media conversion, plan 1 (the dev spike) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Measure and prove, on a throwaway dev cluster with Paul's real files, every claim the spec marks (unverified) or (estimate) and assigns to the spike, and commit a report whose exact figures plans 2 and 3 read, with a spec amendment for every proof that fails.
**Architecture:** A scratch OpenTofu root builds the engine's network, endpoints, DNS firewall, roles, cluster and reaper as plan 3 Task 11 specifies, around a scratch image (Debian 13, its ffmpeg, and one scratch Go program, `mediaspike`). `mediaspike` is both the driver on docs-t1 (assume, presign, run, watch, time) and the probe inside the task (credentials, DNS, network, timer attacks, encodes). Nothing is committed but the report and its fixtures; everything is destroyed at the end.
**Tech Stack:** Go 1.26 (scratch module), OpenTofu, `aws` CLI with profile `kass`, podman on an arm64 builder, Debian 13 `ffmpeg`, Safari (iOS and macOS), Chrome, Firefox, hls.js.
**Spec:** docs/superpowers/specs/2026-11-16-video-conversion-design.md (rev 8, approved)
**Status:** reviewed, round 3 closed (no P1)

## Global Constraints

- Paul-gated (spec decision 1). No AWS resource is created, and no AWS call other than read-only `describe`/`get`/`list` is made, before Paul's one scoped approval in Task 2. Ask again if the work grows past it.
- Dev account only, profile `kass`, region `eu-west-1`. Nothing in the flagship account, nothing on a tenant's store, the dev console untouched.
- Scratch: `$TMPDIR/mediaspike/` on docs-t1 (source, tofu root and state, builds), `~/.cache/mediaspike/inbox/` for Paul's files, `/var/tmp/mediaspike` on the builder. Each removed by its exact path at the end, never by glob. Paul's files never enter git, a log or the report; only `ffprobe` facts with every `tags` object removed do.
- The scratch root mirrors plan 3 Task 11 resource for resource (the network, the four endpoint policies, the DNS allow list, the roles, the task shape), so a proof here is a proof of that module. Where the spike deviates (its own image, the conversion role trusting the operator's principal instead of a console role, extra drill task definitions), the report says so.
- Class rows to measure (§7.1): video short 4 vCPU/8 GB, video long 16 vCPU/32 GB, audio short 1 vCPU/2 GB, audio long 2 vCPU/4 GB, ARM64, Fargate platform 1.4.0.
- Encoding arguments are plan 3 Task 4's and Task 5's exactly, with `-preset` varied over `veryfast`, `faster`, `medium` and `-crf 23`.
- Copy voice for the report: plain, no em dashes. Neutral names in anything committed.

## Review Focus

1. **Start time measured on a toy image.** Fargate pulls the whole image for every task; the start figure must come from an image the size of the real one (Debian 13 slim plus the ffmpeg closure). Test: Task 3 Step 3 records the image size; Task 5 Step 1 times starts on that image only.
2. **iPhone HDR is Dolby Vision 8.4 over HLG.** Numbers cannot show washed-out or blown colours; Paul judges the poster and a 10 s clip against the source on a real iPhone. Test: Task 5 Step 3.
3. **Safari plays what is served the way production serves it.** A file that plays from a local disk can fail behind a presigned redirect or a proxied playlist. Test: Task 7 serves through both paths only.
4. **The session token's length varies.** One AssumeRole sample understates the override size. Test: Task 4 Step 5 takes the longest of 20.
5. **ECS's stopped-task retention varies.** One sample overstates it. Test: Task 4 Step 7 measures three tasks and the report uses the shortest.

---

### Task 1: Prepare, with no AWS calls

**Files (scratch, never committed):**
- Create: `$TMPDIR/mediaspike/src/` (module `mediaspike`, stdlib plus `aws-sdk-go-v2` `sts`, `s3`, `ecs` from the module cache, `GOFLAGS=-mod=mod`), `$TMPDIR/mediaspike/tofu/` (`main.tf`, `variables.tf`, `outputs.tf`), `$TMPDIR/mediaspike/image/Containerfile`, `$TMPDIR/mediaspike/page/index.html`, `$TMPDIR/mediaspike/scope.md`

**Interfaces (scratch):** `mediaspike` subcommands. Driver: `grant --bucket <b> --key <k> --etag <e> --session <minutes>` (AssumeRole of the spike conversion role with plan 3 Task 9's session policy, prints the five transfers in plan 2 Task 1's `media.Transfers` JSON, its struct copied into the scratch module since plan 2 is not built yet, and the token length); `run --class <preset/class> [--command …] [--env K=V]… [--storage <GiB>] [--cpu <units> --memory <MiB>] [--token <t>]` (RunTask as plan 3 Task 9 builds it; prints the ARN and the override byte length); `watch <arn>` (DescribeTasks every 5 s; prints created, pull start/stop, started, each container's start from the codec's metadata log, stopped, stop code, exits); `retention <arn>…` (DescribeTasks every 5 min until `MISSING`). Probe (in the task): `creds`, `dns <name>…`, `net <host:port>…`, `endpoints` (and the driver's `endpoints-verdict`), built to plan 3 Task 7's definition of the endpoint drill and nothing else, `marker`, `hostile-timer`, `deadline` (plan 2's `media.DeadlineSleep` rule, copied), `clock`, `encode --preset <x264> --profile video|audio|poster|hdr` (downloads the transfer's source with resume, runs the plan 3 arguments, reads `memory.peak` of its cgroup, uploads, prints wall times per phase), `playlist <mp4>` (a scratch copy of plan 3's `readFMP4` and `writePlaylist`), `reconnect --cut-at <bytes> --pause-until <unix>`.

- [ ] **Step 1:** Write `mediaspike`. The endpoint drill is not copied: use the branch's `scripts/media-endpoint-drill.sh` and its fixture root `scripts/media-endpoint-drill/` (plan 3 Task 7, the one definition), and run `scripts/media_endpoint_drill_test.py` with its fake `tofu` and `aws` before Task 2 (no AWS call); `go vet` and `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build`. Expected: clean.
- [ ] **Step 2:** Write the tofu root (plan 3 Task 11's resources, as a local module called `module "media_engine"` with Task 11's `drill` input and the root's `variable "media_engine_drill"`, default `null`, so the drill script's five `-target` addresses hold, `name = "mediaspike"`, the bucket `<dev store prefix>mediaspike-<6 hex>` with SSE-S3, versioning off, public access blocked; drill task definitions `late-deadline` (the deadline container on a separate image tag padded with a 2 GB layer), `no-deadline` (the deadline container on a digest that does not exist), `no-start-dep` and `stop-20`). `tofu init -backend=false && tofu validate`. Expected: valid. Read the dev store prefix from the dev root (read-only).
- [ ] **Step 3:** Write the Containerfile: `FROM docker.io/library/debian:13-slim@sha256:<digest>`, `apt-get install --no-install-recommends ffmpeg`, `COPY mediaspike /usr/local/bin/`, `RUN mkdir /scratch && chown 65534:65534 /scratch && chmod 0700 /scratch`, `VOLUME ["/scratch"]` (plan 3's image does the same), `USER 65534:65534`, `ENTRYPOINT ["/usr/local/bin/mediaspike"]`. Record the digest.
- [ ] **Step 4:** Write `scope.md`, the approval request, with: account and region; every resource of Step 2 by type and name, plus one throwaway `t4g.medium` Debian 13 arm64 builder (SSM only, no inbound, 40 GB gp3; or the existing dev root runner if one is up), one dev app `mediaspike` for the playback page; for the foreign-credential gate, all of it made and removed by the drill script's one run in Task 4 Step 3: the fixture root `scripts/media-endpoint-drill/`, with local state in the run directory, makes, in an unrelated account Paul names (he gives a profile there allowed to create them), one IAM user whose identity policy allows `s3:GetObject` on the drill object, `ecr:GetAuthorizationToken` and the pull actions on the spike repository, and `logs:CreateLogStream`/`logs:PutLogEvents` on one log group in that account, plus that log group, named `carlos-media-endpoint-drill-<run id>` in `eu-west-1`, and in dev a drill bucket with one object and a bucket policy admitting that user; the script mints one access key for that user; and the scratch root, through `media_engine_drill`, holds a spike-repository policy admitting that user for the length of the run and, for minutes inside Task 4 Step 3, each of the four endpoint policies under AWS's default full-access policy as a positive control, then `null` again; what each permits (the conversion role trusts only the operator's `kass` principal); traffic effects (none on tenants or the dev console); cost at most 100 US dollars (endpoints about 1 dollar a day, Fargate runs, the builder, about 150 GB of S3 for a week); duration at most 7 days; Task 8's cleanup and its verification. List the files needed from Paul (spec decision 1): 4K60 HDR in Dolby Vision or HLG, a portrait clip with rotation, a variable-frame-rate clip, an ordinary 1080p clip, an hour or more of video, a browser voice recording; and the Safari checks on his iPhone or the tito-studio Mac.

---

### Task 2: Paul's approval

- [ ] **Step 1:** Send `scope.md` to Paul. Wait. Record his approval (verbatim, with the date) at the top of the report draft. Without it, stop here.
- [ ] **Step 2:** Paul puts his files in `~/.cache/mediaspike/inbox/` on docs-t1 (or names where they are). Record each file's size and `ffprobe` stream summary (codecs, dimensions, rotation, frame rates, colour transfer, Dolby Vision profile, duration) in the draft, tags removed.

---

### Task 3: Stand it up, build the image, save the fixtures

- [ ] **Step 1:** `tofu apply` the scratch root (`AWS_PROFILE=kass`). Expected: every resource created; `tofu output` gives the repository, cluster, subnets, groups, roles and bucket.
- [ ] **Step 2:** Start (or reuse) the builder. Over SSM: install podman, copy in the Containerfile and the arm64 `mediaspike`, `podman build`, log in to the spike repository with `aws ecr get-login-password`, push; record the digest. Re-apply with that digest in the task definitions.
- [ ] **Step 3:** Record the image's compressed size and `ffmpeg -version` (the Debian 13 package version). These are the start-time and version baselines (Review Focus 1).
- [ ] **Step 4:** On the builder, with that ffmpeg and plan 3 Task 4's exact arguments on 10 s `lavfi` sources at 320x180 (`testsrc2` with a 440 Hz tone; the same without audio; the tone alone), make `video.mp4`, `video-noaudio.mp4`, `audio.mp4`, and save each one's `ffprobe -show_packets -of json` beside it, and record each file's top-level box sequence (`mediaspike playlist --boxes`) and the exact `-movflags`, `-min_frag_duration` and `-frag_duration` used; plan 3 Task 4's parser and its `TestMuxerArgsMatchTheFixtures` are fixed by these. Save `ffprobe -show_streams -show_format -of json` of Paul's HDR, portrait, VFR and voice files with every `tags` object removed. Copy all of it to docs-t1 as `docs/superpowers/reviews/media-spike-fixtures/fmp4/` and `…/probe/`.
- [ ] **Step 5:** Upload Paul's files to the spike bucket (`aws s3 cp`, multipart). On the builder, derive and upload: a 20-minute 4K cut and a 20-minute 4K HDR cut (`-stream_loop` with stream copy where the source is shorter), an 8-hour WAV and MP3 of the voice recording looped, and a 30 GiB MP4 of the hour-long video looped with stream copy.

---

### Task 4: Isolation, credentials, endpoints, the timer and the ECS behaviours (§7.4 items 3, 4, 5)

Each step runs one or more tasks through `mediaspike run` and records the probe's `PASS`/`FAIL` lines and `watch`'s timeline in the report.

- [ ] **Step 1: Credentials.** `--command creds` on each class. Expected: none of the credential-bearing variables (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_SECURITY_TOKEN`, `AWS_CONTAINER_CREDENTIALS_RELATIVE_URI`, `AWS_CONTAINER_CREDENTIALS_FULL_URI`, `AWS_CONTAINER_AUTHORIZATION_TOKEN`, `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`); `AWS_EXECUTION_ENV` and the region variables are recorded and allowed; `169.254.170.2` serves no credential; `169.254.169.254` unreachable; the v4 task metadata answers but holds no credential.
- [ ] **Step 2: Names and routes.** `dns` for the five allowed names and for `example.com`, `amazonaws.com`, `sts.eu-west-1.amazonaws.com`, `ecs.eu-west-1.amazonaws.com`; `net` to `1.1.1.1:443`, the dev console's private IP on 443 and another dev box's private IP on 22. Expected: only the allowed names resolve; every connection fails. An unsigned `GET` of a spike-bucket object: refused at the S3 endpoint.
- [ ] **Step 3: The endpoint drill.** Run the endpoint drill exactly as plan 3 Task 7 defines it (registry token minted outside the VPC and passed in; the same four authenticated requests under the restrictive policies, AWS's full-access policy, and the restored policies) with the foreign user, on the video-short task definition, passing `--subnets` and `--security-group` from the scratch root's outputs and `--engine-root` naming the scratch root (a Fargate `run-task` needs the first two; the script applies the third with the drill closed, open, closed and finally off). Expected: `endpoints-verdict` exits 0 (A refused, B ok, C refused at all four endpoints) and tofu reports the drill off and the fixture destroyed. Record the table, the policy swap's start and end times, and the restore lines; every one must read `cleaned`. If any reads `NOT CLEANED`, or the run was killed, run `restore <run dir>` until all are clean and tell Paul before Task 5. Causality comes from phase B, not from error text.
- [ ] **Step 4: Non-reuse and isolation.** Two tasks in sequence and two side by side with `--command marker` (writes its task ARN under `/scratch` and `/tmp`, reads for any other ARN, lists `/proc` for foreign PIDs). Expected: each sees only itself; distinct task ARNs and ENIs; and the codec, as `65534`, can create `/scratch/in`, `/scratch/out` and `/scratch/tmp` on the bind mount (record `stat /scratch`: owner, mode).
- [ ] **Step 5: Overrides, size, storage.** Twenty `grant` calls: record the longest token. A `run` with that token and a 512-byte key of 3-byte runes: record the override byte length and whether RunTask accepts it. `--storage 48`: accepted, and `df /scratch` in the task shows it. `--cpu 16384 --memory 32768` on the audio-short definition: accepted or refused (whether size can be set per run). A video-long run at 16 vCPU ARM64: placed, or the capacity error.
- [ ] **Step 6: Idempotency.** RunTask twice with one `clientToken` and the same body: the same task ARN. The same token with a different environment value: record the error code.
- [ ] **Step 7: Retention.** Stop three finished tasks; `retention` on all three. Record each time to `MISSING`; the report uses the shortest (Review Focus 5).
- [ ] **Step 8: Clock.** `--command clock` on each class prints its `CLOCK_REALTIME` against the driver's (NTP on docs-t1) at a shared instant. Record the skew.
- [ ] **Step 9: The timer (activation gates).** `late-deadline`: the codec's metadata log shows `codec` started after `deadline`. `no-deadline`: the task stops; `codec` has no start and no exit code. `no-start-dep` and `stop-20`: record that they run (the console's gate, not ECS, refuses them; plan 2 Task 4). Then, with no driver process running at all: `--command hostile-timer` and `CARLOS_MEDIA_DEADLINE_S=180`: record `startedAt` to `stoppedAt`. Expected: at most 210 s, the deadline container's exit 0, the codec's 137. Again with `CARLOS_MEDIA_GRANT_EXPIRY` 60 s ahead of start: stopped within 60 − 30 + 30 s.
- [ ] **Step 10: Store behaviours (§5.4).** Tag a spike object `carlos-scan=infected` with the operator role; presign a GET and a HEAD through the assumed conversion role. Expected: 403 for both. Presign a PUT with signed `If-None-Match: *` for an existing key. Expected: 412.

---

### Task 5: Throughput, maximums and tone-mapping (§7.4 items 1, 2)

- [ ] **Step 1: Encode matrix.** For each class row, `--command encode` at `veryfast`, `faster` and `medium` on: the ordinary 1080p clip, the portrait clip, the VFR clip, the hour of 1080p (long class), the 20-minute 4K and 4K HDR cuts (long class), and the 8-hour audio files (audio classes). Record per run: RunTask to `RUNNING`, image pull time, download throughput (MB/s), encode wall time and speed (media seconds per second), poster time, upload time, peak memory, and the output's bitrate and file size. Three runs per cell for the short class, one for the rest.
- [ ] **Step 2: Choose the preset.** The slowest of the three whose long-class 1080p speed is at least 3 times real time. That is `x264Preset`.
- [ ] **Step 3: Tone-mapping.** The HDR cut through plan 3's HDR chain on the long class: speed, and whether 30 minutes of it fits the rule in Step 4. Paul views `poster.jpg` and a 10-second excerpt beside the source on his iPhone and says whether the colours read right (Review Focus 2). If the chain does not fit or does not look right, the report proposes refusing HDR with `unsupported_hdr` (a spec amendment). Record the Dolby Vision profile of Paul's file; profile 5 is refused only if a profile 5 sample is tried and fails (`refuseDolbyVision5`).
- [ ] **Step 4: Set the maximums.** With `t_start` the 95th-percentile start, `B` the 5th-percentile download throughput and `v` the 5th-percentile speed at the chosen preset: size maximum `S = min(spec value, B × 15 min)`, rounded down to 5 GiB; duration maximum `D = min(spec value, (40 min − t_start − S/B) × v)`, rounded down to 15 min; separately for video up to 1080p, video above 1080p, and audio. Short classes: the granted duration stays 10 min (video) and 2 h (audio) when `t_start + 1 GiB/B + granted/v` is at most 12 min (video) and 8 min (audio); otherwise the largest multiple of 5 min that fits. Loudness: measure each audio output's integrated loudness and true peak; `codecHeadroomDB` is the largest overshoot above the gain's target seen, rounded up to 0.1 dB, and at least 0.5.
- [ ] **Step 5: Cost.** From the measured task seconds and that day's Fargate ARM64 prices for `eu-west-1` (vCPU-hour, GB-hour, ephemeral storage above 20 GiB) and the endpoints' hourly and per-GB charges: the cost of one minute of video per class, of one hour of audio, and the fixed monthly cost; and the engine cost per allowance minute against decision 6's "at most about 0.6 cents".

---

### Task 6: The 30 GiB source and the grant window (§7.4 item 6)

- [ ] **Step 1:** The 30 GiB source on the long class with `--command encode` and `reconnect --cut-at 10GiB`: download resumed under `If-Match`, converted and uploaded inside the hour. Record each phase's time against the hour.
- [ ] **Step 2: The expired transfer, in a diagnostic configuration.** The production shape cannot reach this case, since the deadline container ends the task 30 s before the grant expires (Task 4 Step 9 proves that). So this run is explicitly a diagnostic: a grant with `--session 15` (AssumeRole's shortest), and a `CARLOS_MEDIA_GRANT_EXPIRY` passed to the deadline container that is two hours later than the grant's real expiry, with `reconnect --cut-at 1GiB --pause-until <real expiry + 60 s>`. Expected: the resumed GET is refused, the codec exits 75, no result object exists, ECS reports the run time. The report labels this run diagnostic and names the one value that differed from production. (The console's mapping to `failed grant_expired` and its cleanup are plan 2's tested code.)
- [ ] **Step 3:** A task whose `CARLOS_MEDIA_GRANT_EXPIRY` is already in the past (the container's view of having waited in `PENDING` past its grant): the deadline container exits at once and the task stops; no output key exists in the bucket.

---

### Task 7: Playback (§7.4 item 7)

- [ ] **Step 1:** Convert the ordinary 1080p clip cut to two minutes (video) and the voice recording (audio) with the chosen preset; write each playlist with `mediaspike playlist`.
- [ ] **Step 2:** Deploy dev app `mediaspike` serving `index.html` and a small handler: `/media/v/video.m3u8` and `/media/a/audio.m3u8` proxied from the bucket with `Content-Type: application/vnd.apple.mpegurl`; `/media/v/video.mp4` and `/media/a/audio.mp4` answered with a 302 to a presigned GET (Review Focus 3). The page has a `<video>` on the MP4, a `<video>` on the playlist (native HLS), an hls.js player (vendored, pinned version recorded) on the playlist, and the same three for audio.
- [ ] **Step 3:** In Safari on iOS (Paul's iPhone), Safari on macOS and Chrome and Firefox (tito-studio Mac): each player starts, seeks to 75 % and plays from there within 3 s, and plays to the end; native HLS only where the browser has it. Record a matrix of pass, fail and the error.
- [ ] **Step 4:** Time a full round trip: browser upload of the clip, POST-equivalent `grant` and `run`, poll until done. This is the acceptance time R4 of plan 3 uses (spec: expected under two minutes).
- [ ] **Step 5:** If progressive playback of the single MP4 fails anywhere, the report proposes the spec's fallback (a second, ordinary faststart MP4, G2 amended), with the failing cells.

---

### Task 8: Report, fixtures, amendments, cleanup

**Files:**
- Create: `docs/superpowers/reviews/2026-11-16-media-conversion-spike.md`, `docs/superpowers/reviews/media-spike-fixtures/fmp4/*`, `docs/superpowers/reviews/media-spike-fixtures/probe/*.json`

- [ ] **Step 1: Also establish the image route.** Whether amadan CI runs on a schedule (amadan CLI help and `.amadan/README.md`); whether `snapshot.debian.org` is reachable from docs-t1 (`curl -sI`, with that host declared). Record which weekly refresh plan 3 Task 8 uses: an amadan schedule, or a Paseo schedule on docs-t1.
- [ ] **Step 2: Write the report:** Paul's approval; environment and image; Paul's files' facts (tags removed); every Task 4 to 7 result as a table; then **Values for plans 2 and 3**, one row each with provisional and measured: `media.EngineRecordRetention` (1 h), `media.MaxOverrideBytes` (8,192) and the worst token length (1,400 in plan 2's test), `video_max` (2 h), `video_max_hi` (30 min), `video_bytes` (40 GiB), `audio_max` (8 h), `audio_bytes` (10 GiB), the four class rows' CPU and memory and whether 16 vCPU ARM64 places, the short classes' granted durations (10 min, 2 h), `x264Preset` (`veryfast`), `x264CRF` (23), the HDR chain and `refuseDolbyVision5` (false), the muxer flags and the top-level box sequence of the fixtures (plan 3 expects `ftyp`, `moov`, then `moof`/`mdat` pairs with `skip_trailer`), whether `/scratch` is writable by 65534, `codecHeadroomDB` (0.5), whether `ephemeralStorage` and task size are accepted per run, platform version (1.4.0), clock skew, the playback matrix and the acceptance time, the weekly image refresh, and the cost table. Then **Spec amendments**: one per failed proof, with the evidence; or "none".
- [ ] **Step 3:** Commit the report and fixtures on the design branch: `docs: media conversion spike report and fixtures`. Paul confirms the report before plan 3 Task 4 starts.
- [ ] **Step 4: Clean up**, then verify each: `tofu destroy` (bucket emptied first) and an `aws resourcegroupstaggingapi get-resources` for the spike's tag showing nothing; the builder terminated (or the root runner's `/var/tmp/mediaspike` removed); the drill's foreign user, key and log group and its bucket, already destroyed by the drill script's own restore (re-run `restore <run dir>` if its directory remains), checked absent once more in that account (`aws iam get-user` answers `NoSuchEntity`; `aws logs describe-log-groups --log-group-name-prefix carlos-media-endpoint-drill-` lists nothing), by Paul or with his credentials; dev app `mediaspike` deleted; `~/.cache/mediaspike/` and `$TMPDIR/mediaspike/` removed by exact path. Tell Paul it is done, with the report's path.

---

## Review log

Round 1 of at most 3: Astra against `99398b7d` (`docs/superpowers/plans/CODEX-FINDINGS-MEDIA-PLANS.md`), revise. Citations checked before acceptance.

| Finding | Handling in this plan |
|---|---|
| F1 P1 foreign-credential test proves nothing (plan 1 half) | Accepted. The foreign user now holds identity, bucket and repository permissions that would allow all five requests; Task 4 Step 3 proves them from outside the VPC and with the endpoint policies swapped to full access, then refused with the real policies. The added resources are in the scope request. |
| F2 P1 expiry drill unreachable | Accepted. Task 6 Step 2 is an explicitly labelled diagnostic configuration (the deadline container given a later expiry); the production-shape deadline-at-expiry test stays in Task 4 Step 9. |
| F9 P1 scratch not writable (spike half) | Accepted. The spike image sets `/scratch` as plan 3's does, and Task 4 Step 4 records that the codec's user can write the bind mount. |
| F10 P1 trailer and audio fragments (spike half) | Accepted. Task 3 Step 4 records the fixtures' box sequence and muxer flags, which plan 3's parser tests depend on. |
| F13 P2 `AWS_*` too broad | Accepted. Task 4 Step 1 checks the credential-bearing variables by name. |
| F3 to F8, F11, F12, F14 to F16 | Plans 2 and 3; nothing changes here. |

Round 2: Astra (`docs/superpowers/plans/CODEX-FINDINGS-MEDIA-PLANS-R2.md`), revise. R2-1 hit stopping rule 2; Paul took Opus's pick on 2026-11-16. A narrow round 3 checks only the endpoint drill.

| Finding | Handling in this plan |
|---|---|
| R2-1 P1 endpoint proof | Accepted, as Paul's pick: Task 4 Step 3 runs the one endpoint drill defined in plan 3 Task 7 (token minted outside the VPC; restrictive, permissive, restored; no error-text assertions). The scope request already holds the permissive swap. |
| R2-4 P2 foreign log group cleanup | Accepted. The log group is named `mediaspike-endpoint-drill`; Task 8 deletes it and verifies its absence, with the user. |
| R2-2, R2-3 | Plan 2. |

Round 3, the last: Astra (`CODEX-FINDINGS-MEDIA-PLANS-R3.md`), no P1, so review is closed; its two P2s are applied without another round.

| Finding | Handling in this plan |
|---|---|
| R3-1 P2 `logs:CreateLogStream` | Plan 3's definition; this plan's scope already granted it. |
| R3-2 P2 cleanup only on success | Accepted. The spike's scratch drill script carries plan 3's unconditional cleanup (trap before the first create, `state` file, restore, delete and verify on every exit, `cleanup <run dir>` for a kill), and plan 3's failure-path test runs against it before any AWS call; Task 4 Step 3 requires every cleanup line to read `cleaned`, and Task 8 checks once more. |
