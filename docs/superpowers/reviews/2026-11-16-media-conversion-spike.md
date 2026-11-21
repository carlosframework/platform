# Media conversion spike report (plan 1)

Plan: `docs/superpowers/plans/2026-11-16-media-conversion-plan-1-spike.md`, Tasks 2 to 8, as adapted by the approved scope (`scope.md`, "How this differs from plan 1"). Spec: `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (rev 8). Code under test: media conversion as merged on main, f359ec13.

## Approval

Paul, 2026-11-19, on the scope request: "go ahead on those steps". The scope: dev account 640012953448 only (profile `kass`, `eu-west-1`), the real `media-engine` module and the real image, at most 100 US dollars and 7 days from the first apply. On 2026-11-20 he supplied the files in `~/.cache/mediaspike/inbox/`.

First apply: 2026-11-20 06:03 UTC. Everything was tagged `purpose=mediaspike`, `expires=2026-11-27`.

## Summary

- **Passed:** no credentials in the task; only the five allowed names resolve; no route out of the engine VPC; an unsigned GET is refused; tasks share nothing; `/scratch` is writable by 65534; overrides, storage and task size are accepted per run; idempotency holds; the deadline container ends a hostile codec within deadline + 30 s and before the grant expires; the real refusal gate refuses `no-start-dep` and `stop-20`; the infected tag and create-only PUT behave as §5.4 says; the 30 GiB source survives a cut connection and finishes inside the hour; an expired grant ends with exit 75 and no result; the image's own selftest passes on all four classes; plan 3's fixture and real-encode tests pass on arm64.
- **Failed, with an amendment below:** (1) the short video class cannot take sources above 1080p: at 4 vCPU a 4K HDR source converts at 0.27 times real time; (2) 4K HDR costs about 1.0 cent of engine time per minute at the chosen preset, over decision 6's "about 0.6 cents"; (3) two hours of 1080p HDR does not fit the long class's 40-minute budget.
- **Values that changed:** `x264Preset` is `medium`, not `veryfast` (plan 1 Task 5 Step 2's rule); `video_max` is 75 min, not 2 h, because 1080p HDR converts at 2.71 times real time on the long class; the worst session token is 1,078 characters, not 1,400; ECS records a task as STOPPED 23 to 35 s after its last container dies.
- **Defects in the merged code (not spec changes):** `mediaimage push` cannot push to ECR (ECR answers a blob `PATCH` with 201, the code accepts only 202); the `media-engine` module re-registers all four task definitions and rewrites both DNS domain lists on every apply; the committed `fmp4/args.txt` fixture predates the audio `sample_fmts=fltp` argument.
- **Pending:** Paul's Safari checks (Task 5 Step 3's colour judgement and Task 7 Step 3's playback matrix), and the foreign-credential endpoint drill (Task 4 Step 3), which waits for a profile in an unrelated account.

## Environment and image

| Item | Value |
|---|---|
| Account, region | 640012953448 (dev), `eu-west-1`, profile `kass` |
| Engine | `infra/modules/media-engine` at f359ec13 as `module "media_engine"`, `name = "mediaspike"`; stand-in console role `mediaspike-console` trusting only `user/remote-agent` |
| Fargate | platform 1.4.0, ARM64, every task |
| Image | `make media-image` at f359ec13: `sha256:f263051bc3bc2aa1db55fbf74d9c1480331959eee4c706ee912fd3573077b083`, built_at 2026-11-19T23:57:49Z, 3 layers, 209,555,806 bytes compressed |
| ffmpeg | Debian `7:7.1.5-0+deb13u1` (`ffmpeg version 7.1.5-0+deb13u1`) |
| Probe image | the real image plus one layer (the `mediaspike` probe), `sha256:cacd0640…7adb` (rebuilt once to add a heartbeat probe; first build `sha256:a3c45f27…b2b7`) |
| Padded image | the real image plus a 2 GiB random layer, `sha256:da6adf70…22e6` |
| Builder | `mediaspike-builder`, t4g.medium, Debian 13 arm64, SSM only |

The image was pushed with `mediaimage push` patched in the scratch clone to accept 201 (see "Defects"). The pushed digest is the one `make media-image` printed. Podman re-compressed the base layers when it pushed the probe and padded images, so those two carry the same files under different layer digests.

## Paul's files

`ffprobe -show_streams -show_format` with every `tags` object and the file name removed. Full JSON: `media-spike-fixtures/probe/iphone-hdr-portrait.json`, `iphone-4k60-hdr-vfr.json`, `browser-voice.json`.

| File | Size | Duration | Video | Colour | Dolby Vision | Rotation | Frame rate | Audio and other tracks |
|---|---|---|---|---|---|---|---|---|
| iPhone portrait clip | 3,647,748 B, 13.3 Mbit/s | 2.200 s | HEVC Main 10, 1920x1080, yuv420p10le | HLG (`arib-std-b67`), BT.2020 | profile 8, level 4, compatibility 4 (8.4) | -90 | 30/1, constant | AAC LC stereo 48 kHz; APAC 4-channel (spatial audio); 7 `mebx` data tracks |
| iPhone 4K60 clip | 14,624,755 B, 56.6 Mbit/s | 2.067 s | HEVC Main 10, 3840x2160, yuv420p10le | HLG, BT.2020 | profile 8, level 9, compatibility 4 (8.4) | -90 | nominal 60/1, average 1230/31 (39.7): variable | AAC LC stereo 48 kHz; APAC 4-channel; 7 `mebx` data tracks |
| Browser voice | 46,080 B, 256 kbit/s | 1.440 s | none | | | | | MP3 mono 48 kHz |

No Dolby Vision profile 5 sample was supplied, so `refuseDolbyVision5` was not tested.

### What I derived, and how

Plan 1 asks for files Paul did not supply. Each was made on the builder with the image's own ffmpeg and stays in the spike bucket only.

| Derived file | From | How | Facts |
|---|---|---|---|
| Ordinary SDR 1080p clip | the portrait clip | tone-mapped (the handler's `zscale`/`tonemap=hable` chain), rotation dropped so it plays landscape, x264 12 Mbit/s, first audio track | H.264 1920x1080 BT.709 30 fps, 2.217 s |
| 1080p SDR, 2 min, 9 min 30 s, 10 min, 1 h | that clip | `-stream_loop -1 -t … -c copy` | 188 MB; 892 MB; 939 MB; 5.63 GB |
| 30 GiB source | a 40 Mbit/s CBR version of the same clip | `-stream_loop -1 -fs 30GiB -c copy`, `moov` at the end | 32,220,428,272 B, 1 h 43 min 24 s |
| 4K SDR, 2 min and 20 min | the 4K60 clip | tone-mapped, x264 45 Mbit/s, autorotated (stored 2160x3840), VFR kept; then looped | 637 MB; 6.37 GB |
| 4K HDR, 2 min and 20 min | the 4K60 clip | looped with stream copy | HEVC HLG 3840x2160; 823 MB; 8.23 GB. The 20-minute cut lost the Dolby Vision configuration record in the copy (`-strict unofficial` notwithstanding), so it is plain HLG; the 2-minute cut was not checked |
| 1080p HDR, 9 min 30 s and 30 min | the portrait clip | looped with stream copy | HEVC HLG 1920x1080; 890 MB; 2.81 GB (Dolby Vision record not checked) |
| Voice, 1 h 55 min MP3 and 8 h MP3 | the voice file | looped, stream copy | 221 MB; 922 MB |
| Voice, 45 min WAV and 8 h WAV | the voice file | looped, PCM s16le 48 kHz mono | 259 MB; 2.76 GB |
| MediaRecorder-shaped WebM | the voice file | looped to 60 s, Opus 48 kbit/s, WebM written to a pipe with `-live 1`: no duration in the header, no cues (ffprobe reports duration N/A) | 356 KB |

## Task 3: stand-up and fixtures

- `tofu apply` created the module and the scratch resources in scope.md. The real image's selftest (`carlos-media selftest video|audio`) passed on all four classes: `tls-roots`, `video-1080p`, `video-portrait-rotated`, `video-pq-4k`, `video-location-tag`, `audio-voice-webm-live`, `audio-silent-wav`, `audio-mp3-cover-art`.
- On the arm64 builder, in the real image, `TestRegenerateFMP4Fixtures`, `TestRealVideoEncodes`, `TestRealAudioEncodes`, `TestReadFMP4Fixtures`, `TestMuxerArgsMatchTheFixtures` and `TestRegenerateProbeFixtures` all passed.
- `media-spike-fixtures/fmp4/` holds the arm64 regeneration. Durations and packet timing match the committed amd64 fixtures exactly; packet sizes differ (x264's arm64 code paths), and the box sequence is the same: `ftyp moov (moof mdat)x3` for all three files, no `mfra`. The regenerated probe fixtures are byte-identical to the committed ones.
- Muxer flags, as used: video `-movflags +frag_keyframe+empty_moov+default_base_moof+skip_trailer -min_frag_duration 4000000`; audio `-movflags +empty_moov+default_base_moof+skip_trailer -frag_duration 4000000`.

## Task 4: isolation, credentials, endpoints, timer, ECS behaviour

| Step | Check | Result |
|---|---|---|
| 1 | `drill creds` on all four classes | PASS each: no credential variable (set: `AWS_DEFAULT_REGION`, `AWS_EXECUTION_ENV`, `AWS_REGION`); 169.254.170.2 answers with no credential; 169.254.169.254 unreachable; task metadata holds no credential |
| 2 | `drill dns` | PASS: the five allowed names resolve; `example.com`, `amazonaws.com`, `sts.eu-west-1…`, `ecs.eu-west-1…` do not |
| 2 | `drill net 1.1.1.1:443 <dev console>:443 <dev box>:22` | PASS: no connection to any |
| 2 | unsigned GET of a spike object (probe `unsigned`) | PASS: 403 |
| 3 | endpoint drill with a foreign user | **pending**: no profile in an unrelated account yet |
| 4 | `marker`, two in sequence and two side by side | PASS: four task ARNs, four ENIs, four addresses; no foreign marker; each codec sees one process (itself, PID 1); `/tmp` is read-only; `/scratch` is `65534:65534` mode `0700`, 20.5 GiB, and `in`, `out`, `tmp` can be made. Capabilities all zero; `NoNewPrivs` is 0 |
| 5 | 20 grants | token length 1,032 to 1,078 characters; longest 1,078; the token appears once in the payload |
| 5 | real launch with a 512-byte key of 3-byte runes | accepted; overrides 6,615 bytes with a 1,054-character token, so 6,639 with the longest; limit 8,192 |
| 5 | `--storage 48` | accepted; `/scratch` is 48.1 GiB |
| 5 | task CPU and memory override (audio-short definition at 16 vCPU / 32 GiB) | accepted; ran at 16384 / 32768 |
| 5 | 16 vCPU ARM64 | placed every time (15 tasks at 16 vCPU) |
| 6 | RunTask twice with one `clientToken` and one body | same task ARN |
| 6 | same token, different environment | refused: HTTP 400 `ConflictException`, "The provided clientToken is already in use with a different request." |
| 7 | stopped-task retention | see "Retention" below |
| 8 | clock against S3's `Date` tick | tasks: offset -932 to -978 ms on every class; docs-t1 (NTP synchronised): -921 to -962 ms; bound about 60 ms. The constant offset is the method's and cancels: skew under 0.1 s, not distinguishable from zero |
| 9 | `late-deadline` (2 GiB padded deadline image) | PASS: pull 33 s; `deadline` started 06:14:46.576, `codec` 06:14:46.839 |
| 9 | `no-deadline` (deadline image that does not exist) | PASS: `TaskFailedToStart`, `CannotPullContainerError`; codec has no start and no exit code |
| 9 | `no-start-dep`, `stop-20` | ECS runs both; the real refusal gate refuses them (`depends_on`, `stop_timeout`) |
| 9 | `drill hostile-timer`, deadline 180 s | deadline exit 0, codec 137, stop code `EssentialContainerExited` |
| 9 | the same, grant expiry 69 s after start | deadline exited at expiry - 30.3 s; codec 137 |
| 10 | object tagged `carlos-scan=infected` | real `Head`: denied; presigned GET 403; presigned HEAD 403 |
| 10 | create-only output PUT | first 200, second 412 |

**The timer, in detail.** ECS's `stoppedAt` does not show when the codec died, so I ran the same two cases with a probe that ignores SIGTERM and logs every 250 ms (`heartbeat`, on the probe definition, the real deadline container beside it):

| Case | Deadline container exit | Codec's last sign of life | ECS `stoppedAt` |
|---|---|---|---|
| deadline 180 s | 179.6 s after start | 209.5 s after start | 244.5 s after start |
| expiry 69.3 s after start | 38.4 s after start (expiry - 30.3 s) | 68.8 s after start (0.4 s before expiry) | 33 s after expiry |

The codec is dead by deadline + 30 s and before the grant expires. Plan 1 asked for `startedAt` to `stoppedAt` of at most 210 s; ECS's figure is 244.5 s because `stoppedAt` comes about 35 s after the codec dies. The claim behind the check holds; the check read the wrong timestamp.

**Retention (Step 7).** Four stopped tasks (`stoppedAt` 06:10:15 to 06:11:26), described every 5 minutes. All four were present at 07:08:24 and all four answered `MISSING` at 07:13:24, in the same pass. The shortest bound: the last to stop was retained at least 56 min 58 s and was gone by 61 min 58 s. ECS keeps a stopped task about an hour, and drops them in batches.

**Grant already expired at start (Task 6 Step 3, recorded here as it is an ECS behaviour).** Stop code `TaskFailedToStart`, no `startedAt`, deadline exit 0, codec exit 143 ("stopped: context canceled"), no output and no result object. `media.ClassifyStop` on those facts answers `deadline_exceeded`.

## Task 5: throughput, maximums, tone-mapping, cost

Every encode ran the real handler (`mediahandler.Run`) through the probe, which only swaps `-preset` and times each phase. Start is RunTask to RUNNING. Speed is converted media seconds per second of the main encode (`video.mp4` or `audio.mp4`). Audio speed counts the encode alone; with the loudness measurement the whole codec runs at 23.8 times real time on audio-short and 44 times on audio-long.

| Class | Source | Preset | Runs | Start s | Pull s | Download MB/s | Encode s | Speed (x real time) | Poster s | Upload s | ffmpeg peak RSS MiB | Output kbit/s | Result |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| audio short | MP3, 1 h 55 min | n/a | 3 | 21.3 | 10.0 | 98.5 | 146.6 | 46.89 to 47.34 | 0.0 | 0.6 | 55 | 57 | done |
| audio short | MP3, 8 h | n/a | 1 | 23.0 | 10.2 | - | - | - | - | - | - | - | needs_long_class |
| audio short | WAV, 45 min | n/a | 3 | 23.6 | 10.1 | 99.3 | 55.1 | 48.92 to 49.09 | 0.0 | 0.3 | 57 | 56 | done |
| audio short | WebM/Opus recorder, 1 min | n/a | 3 | 23.0 | 10.0 | 5.8 | 1.5 | 39.26 to 39.54 | 0.0 | 0.1 | 55 | 66 | done |
| audio long | MP3, 8 h | n/a | 1 | 19.3 | 7.0 | 97.9 | 353.1 | 81.55 | 0.0 | 2.0 | 55 | 57 | done |
| audio long | WAV, 8 h | n/a | 1 | 22.0 | 7.0 | 99.8 | 358.9 | 80.24 | 0.0 | 2.0 | 57 | 56 | done |
| video short | 1080p HDR (portrait clip looped), 9 min 30 s | medium | 3 | 27.5 | 4.8 | 96.1 | 531.9 | 1.07 to 1.08 | 0.3 | 1.3 | 484 | 1883 | done |
| video short | 4K HDR, 2 min | veryfast | 3 | 20.2 | 5.2 | 99.5 | 339.8 | 0.31 to 0.50 | 0.9 | 0.5 | 684 | 2647 | done |
| video short | 4K HDR, 2 min | faster | 3 | 20.4 | 5.5 | 98.4 | 416.6 | 0.29 to 0.29 | 0.9 | 0.5 | 714 | 2647 | done |
| video short | 4K HDR, 2 min | medium | 3 | 24.3 | 5.4 | 99.8 | 444.1 | 0.27 to 0.27 | 0.9 | 0.5 | 780 | 2646 | done |
| video short | Portrait HDR clip, 2.2 s | veryfast | 3 | 19.5 | 5.2 | 73.0 | 2.4 | 0.83 to 1.22 | 0.6 | 0.1 | 370 | 1748 | done |
| video short | Portrait HDR clip, 2.2 s | faster | 3 | 19.5 | 5.2 | 68.9 | 3.1 | 0.74 to 0.77 | 0.7 | 0.1 | 400 | 1975 | done |
| video short | Portrait HDR clip, 2.2 s | medium | 3 | 23.8 | 5.0 | 60.8 | 3.2 | 0.62 to 0.97 | 0.6 | 0.1 | 475 | 1946 | done |
| video short | 1080p SDR, 10 min 0.07 s | veryfast | 3 | 23.5 | 5.4 | - | - | - | - | - | - | - | needs_long_class |
| video short | 1080p SDR, 10 min 0.07 s | faster | 3 | 19.4 | 5.4 | - | - | - | - | - | - | - | needs_long_class |
| video short | 1080p SDR, 10 min 0.07 s | medium | 3 | 25.2 | 5.2 | - | - | - | - | - | - | - | needs_long_class |
| video short | 1080p SDR, 9 min 30 s | veryfast | 3 | 19.9 | 5.2 | 99.9 | 207.4 | 2.46 to 3.49 | 0.3 | 1.3 | 275 | 1791 | done |
| video short | 1080p SDR, 9 min 30 s | faster | 3 | 19.9 | 4.9 | 99.9 | 220.7 | 2.58 to 2.59 | 0.2 | 1.4 | 307 | 2027 | done |
| video short | 1080p SDR, 9 min 30 s | medium | 3 | 19.3 | 5.1 | 99.9 | 359.6 | 1.26 to 1.82 | 0.2 | 1.4 | 370 | 1968 | done |
| video short | 4K SDR, 2 min | veryfast | 1 | 19.2 | 5.5 | 92.6 | 115.7 | 1.04 | 0.9 | 0.5 | 447 | 2648 | done |
| video short | 4K SDR, 2 min | faster | 1 | 19.7 | 4.8 | 99.9 | 137.8 | 0.87 | 0.9 | 0.5 | 482 | 2649 | done |
| video short | 4K SDR, 2 min | medium | 1 | 23.8 | 5.8 | 99.9 | 168.4 | 0.71 | 0.9 | 0.5 | 586 | 2648 | done |
| video short | 4K60 HDR VFR clip, 2.1 s | veryfast | 3 | 22.8 | 5.5 | 91.4 | 7.2 | 0.29 to 0.30 | 2.4 | 0.1 | 720 | 3361 | done |
| video short | 4K60 HDR VFR clip, 2.1 s | faster | 3 | 19.8 | 4.9 | 86.2 | 5.8 | 0.28 to 0.44 | 1.9 | 0.1 | 767 | 3360 | done |
| video short | 4K60 HDR VFR clip, 2.1 s | medium | 3 | 19.3 | 5.4 | 91.4 | 7.2 | 0.26 to 0.41 | 2.2 | 0.2 | 801 | 3303 | done |
| video long | 1080p SDR, 30 GiB, 1 h 43 min | medium | 1 | 23.0 | 5.1 | 95.0 | 1144.1 | 5.42 | 0.3 | 14.5 | 644 | 2141 | done |
| video long | 1080p HDR (portrait clip looped), 30 min | veryfast | 1 | 19.9 | 6.4 | 95.6 | 749.7 | 2.40 | 0.3 | 3.4 | 684 | 1685 | done |
| video long | 1080p HDR (portrait clip looped), 30 min | medium | 1 | 20.6 | 4.2 | 98.0 | 663.1 | 2.71 | 0.2 | 3.8 | 795 | 1871 | done |
| video long | 4K HDR, 20 min | veryfast | 1 | 30.2 | 4.2 | 100.0 | 805.7 | 1.49 | 0.5 | 3.6 | 1441 | 2634 | done |
| video long | 4K HDR, 20 min | faster | 1 | 19.0 | 5.5 | 99.9 | 879.8 | 1.36 | 0.6 | 3.6 | 1472 | 2634 | done |
| video long | 4K HDR, 20 min | medium | 1 | 29.6 | 4.6 | 100.0 | 997.9 | 1.20 | 0.6 | 3.6 | 1558 | 2634 | done |
| video long | 1080p SDR, 1 h | veryfast | 1 | 20.3 | 5.1 | 96.9 | 347.8 | 10.35 | 0.2 | 7.8 | 514 | 1957 | done |
| video long | 1080p SDR, 1 h | faster | 1 | 31.7 | 5.5 | 100.0 | 637.0 | 5.65 | 0.3 | 8.7 | 547 | 2207 | done |
| video long | 1080p SDR, 1 h | medium | 1 | 19.3 | 4.6 | 100.0 | 615.7 | 5.85 | 0.2 | 8.3 | 630 | 2106 | done |
| video long | 4K SDR, 20 min | veryfast | 1 | 20.3 | 4.7 | 96.1 | 226.9 | 5.29 | 0.4 | 3.6 | 934 | 2634 | done |
| video long | 4K SDR, 20 min | faster | 1 | 28.6 | 4.4 | 100.0 | 369.6 | 3.25 | 0.6 | 3.6 | 962 | 2634 | done |
| video long | 4K SDR, 20 min | medium | 1 | 17.0 | 4.2 | 99.3 | 307.0 | 3.91 | 0.4 | 3.5 | 1050 | 2634 | done |

Across 105 tasks: start p50 20.2 s, p95 31.7 s, max 34.5 s; image pull p50 5.1 s, p95 10.1 s. Download throughput over 54 transfers of more than 2 s: p5 95.3 MB/s, median 99.9 MB/s, the same on every class. Upload of 1.66 GB took 14.5 s.

Fargate ARM64 hosts are not all equal: the same cell varied by up to 45 % (short 1080p `medium` 1.26 to 1.82). The long cells ran once each, so their 5th percentile is a single sample.

Output size does not track the preset: `-maxrate 2500k` caps every 4K output at about 2.63 Mbit/s whatever the preset.

### Step 2: the preset

Long-class 1080p speed: `veryfast` 10.35, `faster` 5.65, `medium` 5.85 times real time. The slowest preset at or above 3 times is **`medium`**. `x264Preset` should be `medium`. At `medium` a minute of 1080p costs 0.21 cents on the long class against 0.13 at `veryfast`.

### Step 3: tone-mapping

The HDR chain ran on both of Paul's Dolby Vision 8.4 clips, on 9.5- and 30-minute stream-copy loops of the portrait clip and on the 20-minute 4K HLG cut, with no error. On the long class at `medium` it converts 4K HDR at 1.20 times real time, so 30 minutes of it takes 25 minutes, and with a 40 GiB download (7.5 min) and the start it fits Step 4's 40 minutes (33 min). Whether the colours read right is Paul's call on a real iPhone; the comparison page is up (see "Safari checks").

### Step 4: maximums

Inputs: `t_start` = 31.7 s (p95), `B` = 95.3 MB/s (p5), `v` the 5th-percentile speed at `medium`. Up to 1080p, the slowest source is HDR: Paul's portrait clip looped to 30 minutes runs at 2.71 times real time on the long class (2.40 on another host at `veryfast`), against 5.85 for SDR.

| Value | Rule | Result |
|---|---|---|
| `video_bytes` | min(40 GiB, B x 15 min = 79.9 GiB), down to 5 GiB | 40 GiB (unchanged) |
| `audio_bytes` | min(10 GiB, 79.9 GiB) | 10 GiB (unchanged) |
| `video_max` (up to 1080p) | min(2 h, (40 min - 31.7 s - 451 s) x 2.71) = min(2 h, 86.6 min), down to 15 min | **75 min**. SDR alone (5.85) would allow the full 2 h |
| `video_max_hi` (above 1080p) | min(30 min, (40 min - 31.7 s - 451 s) x 1.20) = min(30 min, 38.4 min) | 30 min (unchanged) |
| `audio_max` | min(8 h, (40 min - 31.7 s - 113 s) x 44) | 8 h (unchanged) |
| Short video granted, up to 1080p | 31.7 s + 11.3 s + 10 min / 1.07 (1080p HDR; SDR p5 1.32) = 10.1 min, at most 12 | 10 min (unchanged) |
| Short video granted, 4K SDR | 10 min / 0.71 alone is 14.1 min; 5 min fits (7.8 min) | 5 min |
| Short video granted, 4K HDR | 5 min / 0.27 alone is 18.5 min | none fits (amendment 1) |
| Short audio granted | 31.7 s + 11.3 s + 2 h / 23.8 = 5.8 min, at most 8 | 2 h (unchanged) |

A 10-minute source that is 70 ms long over (looped with `-t 600`) is refused on the short class with `needs_long_class`, as is an 8-hour MP3 on audio-short. The rule works; the console must expect it at the boundary.

### Loudness

All outputs were gain-limited by the true-peak ceiling (gain 6.15 to 6.35 dB on a -23.4 LUFS, -8.2 dBTP voice), aiming at -2.0 dBTP. Measured outputs: -1.8 to -2.1 dBTP, -17.0 to -17.3 LUFS. The largest overshoot above the gain's target is 0.25 dB, so `codecHeadroomDB` stays at its floor, 0.5. No output went over the -1.5 dBTP ceiling, so no second encode ran.

### Step 5: cost

Prices on 2026-11-20, `eu-west-1`: Fargate ARM64 $0.03238 per vCPU-hour, $0.00356 per GB-hour, ephemeral storage above 20 GiB $0.000122 per GB-hour; interface endpoint $0.011 per hour per AZ, $0.01 per GB processed. Billed time is image pull start to STOPPED.

| Cell (`medium`) | Engine cost per media minute |
|---|---|
| video short, 1080p 9 min 30 s | 0.19 cents |
| video long, 1080p 1 h | 0.21 cents |
| video long, 1080p 30 GiB, 1 h 43 min (39 GiB scratch) | 0.20 cents |
| video short, 1080p HDR 9 min 30 s | 0.27 cents |
| video long, 1080p HDR 30 min | 0.43 cents |
| video short, 4K SDR 2 min | 0.46 cents |
| video long, 4K SDR 20 min | 0.36 cents |
| video short, 4K HDR 2 min | 1.07 cents |
| video long, 4K HDR 20 min | 0.98 cents (0.81 at `veryfast`) |
| audio, any class | 0.003 cents (0.03 cents per allowance minute at a tenth) |
| a 2-second clip | about 0.1 cent per job: start and teardown dominate |

Fixed monthly cost of one engine: three interface endpoints in two AZs, $48.18; S3 gateway endpoint, free; the reaper (one Lambda call a minute), DNS Firewall queries, logs and ECR storage, under $1. About $49 a month.

Against decision 6's "at most about 0.6 cents per minute": 1080p SDR passes at a third of it, 1080p HDR and 4K SDR pass, 4K HDR does not (amendment 2).

## Task 6: the 30 GiB source and the grant window

| Run | Result |
|---|---|
| 30 GiB, long class, `medium`, connection cut at 10 GiB | first GET broke at 10,737,418,240 bytes (115 s, 93 MB/s); the handler resumed under `If-Match` 1 s later; the second GET answered 206 with the remaining 21,483,010,032 bytes in 224 s. Download 339 s, encode 1,144 s (5.42 times real time for 1 h 43 min), upload 14.5 s. Codec done 25 min after RunTask, 34.6 min before the grant expired |
| Diagnostic: expired transfer | **Diagnostic configuration**, not production: a 15-minute grant, and the deadline container told the grant expires two hours later than it does. The source GET was cut at 1 GiB and the resume held until expiry + 60 s. S3 refused the resumed GET with **400** (an expired session token, not 403). The codec logged `failed: source_unreadable`, then "the grant has expired; no result is written", and exited 75. No output and no result object exist. ECS run time 958 s |
| Grant expired before start | see Task 4: deadline exits at once, the task stops, no output |

## Task 7: playback

The production path is up on dev app `mediaspike` (account `ops`, Dublin): the page and hls.js 1.7.4 (npm tarball, sha512 integrity checked; `hls.min.js` sha256 `cfc70cc9…3bbe`) on the app's origin; `video.m3u8` and `audio.m3u8` proxied from the bucket with `application/vnd.apple.mpegurl`; `video.mp4` and `audio.mp4` answered with a 302 to a presigned GET. The video is the real `carlos-media codec` output (module task definition, built-in `veryfast`) of the 2-minute 1080p clip; the audio is the handler's output of the MediaRecorder-shaped WebM. The store bucket carries the CORS rule `carlos store uploads enable` writes (spec §5.6), for the app's origin only, so hls.js reads the MP4 the way it would from a real store. A ranged GET through the 302 answers 206 with the fragment's bytes.

The page holds presigned URLs that expire on 2026-11-27 and no AWS key; everything sits under an unguessable path prefix, anything else answers 404. Each player's events are sent back to the app's log.

**Playback matrix: pending Paul.** Each cell: the player starts, a seek to 75 % plays again within 3 s, and it plays to the end.

| Player | Safari, iPhone | Safari, Mac | Chrome, Mac | Firefox, Mac |
|---|---|---|---|---|
| video, `video.mp4` by 302 | pending | pending | pending | pending |
| video, `video.m3u8` native HLS | pending | pending | no native HLS | no native HLS |
| video, `video.m3u8` with hls.js | pending | pending | pending | pending |
| audio, `audio.mp4` by 302 | pending | pending | pending | pending |
| audio, `audio.m3u8` native HLS | pending | pending | no native HLS | no native HLS |
| audio, `audio.m3u8` with hls.js | pending | pending | pending | pending |

Checked from docs-t1 meanwhile: both playlists answer 200 with the HLS type through the app; the MP4s answer 302, and a ranged GET through the redirect answers 206 with one fragment's bytes; S3 answers the app's origin with the CORS headers hls.js needs. Task 7 Step 5 (a faststart fallback) waits on the matrix.

**Acceptance time (Step 4).** For the 2-minute 1080p clip through the real launch: grant 1.1 s; RunTask to RUNNING 25.6 s; codec done, result written, 62.7 s after RunTask; ECS STOPPED at 86.0 s. From submission to result: 64 s. The browser upload is separate and depends on the uplink: 188 MB from docs-t1 took 39.3 s. Set the acceptance time at 2 minutes from submission to result.

## Task 8 Step 1: the image route

- amadan CI has no schedules: neither `amadan --help` nor `amadan ci --help` has a schedule or cron command, and `.amadan/README.md` describes push-triggered runs only.
- `snapshot.debian.org` answers from docs-t1 (HTTP/2 200).
- So the weekly `make media-image-lock` refresh belongs to a Paseo schedule on docs-t1.

## Defects found in the merged code

These are code fixes, not spec changes.

1. **`mediaimage push` cannot push to ECR.** ECR answers the blob upload's `PATCH` with `201 Created` (and a `Location` and `Range`), not `202 Accepted`. Reproduced with curl against the spike repository. `cmd/mediaimage/push.go`'s `uploadBlob` accepts only 202, so the first push fails with `upload: HTTP 201`. Accepting 201 as well, as other registry clients do, is enough: the patched scratch build pushed the image and read back the same digest. This blocks the first release push.
2. **The `media-engine` module never settles.** Every plan replaces all four `aws_ecs_task_definition.engine` (ECS adds empty `add`, `portMappings`, `systemControls`, `volumesFrom`, `mountPoints`, `environment` lists the module does not write) and updates both `aws_route53_resolver_firewall_domain_list` resources in place. Each apply therefore registers four new revisions, and old ones stay active by design. The console pins a revision through `CARLOS_MEDIA_ENGINE`, so this is churn rather than breakage, but a plan never reads "no changes".
3. **`fmp4/args.txt` is stale.** The committed fixture's audio filter is `aformat=channel_layouts=stereo:sample_rates=48000,volume=0.00dB`; the code now writes `…:sample_rates=48000:sample_fmts=fltp,volume=0.00dB`. `TestMuxerArgsMatchTheFixtures` still passes because it compares the muxer flags only. The arm64 regeneration in `media-spike-fixtures/fmp4/` carries the current arguments.

## Values for plans 2 and 3

| Value | Provisional | Measured | Change? |
|---|---|---|---|
| `media.EngineRecordRetention` | 1 h | at least 57 min, gone by 62 min (shortest of four) | no: the console only waits this long after the deadline before it calls a missing task lost, so a bound slightly over the real retention costs a few minutes and nothing else |
| `media.MaxOverrideBytes` | 8,192 | 8,192 (ECS's limit); worst case seen 6,639 | no |
| Worst session token length | 1,400 (plan 2's test) | 1,078 (20 grants, 1,032 to 1,078) | yes, lower: 1,400 stays a safe test value |
| `video_max` | 2 h | 75 min by the plan's rule, set by 1080p HDR (SDR alone: 2 h) | **yes** |
| `video_max_hi` | 30 min | 30 min | no |
| `video_bytes` | 40 GiB | 40 GiB | no |
| `audio_max` | 8 h | 8 h | no |
| `audio_bytes` | 10 GiB | 10 GiB | no |
| Class rows (CPU, memory) | video short 4/8, long 16/32, audio short 1/2, long 2/4 | as provisional; 16 vCPU ARM64 always placed | no |
| Short classes' granted durations | 10 min, 2 h | 10 min up to 1080p; above 1080p see amendment 1; 2 h | yes, above 1080p |
| `x264Preset` | `veryfast` | `medium` | **yes** |
| `x264CRF` | 23 | 23 | no |
| HDR chain | `zscale` linear, `tonemap=hable`, BT.709 | runs on Dolby Vision 8.4 and HLG; colours pending Paul | pending |
| `refuseDolbyVision5` | false | not tested (no profile 5 sample) | no |
| Muxer flags and box sequence | `ftyp`, `moov`, `moof`/`mdat` pairs, `skip_trailer` | as expected on arm64 | no |
| `/scratch` writable by 65534 | yes | yes, `65534:65534 0700` | no |
| `codecHeadroomDB` | 0.5 | 0.5 (largest overshoot 0.25 dB) | no |
| `ephemeralStorage` per run | accepted | accepted (48 GiB, 39 GiB) | no |
| Task size per run | unknown | accepted | new |
| Platform version | 1.4.0 | 1.4.0 | no |
| Clock skew | unknown | under 0.1 s | new |
| ECS `stoppedAt` after the last container dies | not in the plans | 23 to 35 s later | new: plan 2 must not read `stoppedAt` as the codec's death |
| Task start (RunTask to RUNNING) | under 2 min expected | p50 20.1 s, p95 31.5 s | new |
| Playback matrix | | pending Paul | pending |
| Acceptance time (R4) | under 2 min | 64 s submission to result; set 2 min | no |
| Weekly image refresh | amadan schedule or Paseo | Paseo schedule on docs-t1 | settled |
| Engine cost per minute | about 0.6 cents | 0.19 to 0.21 (1080p SDR), 0.27 to 0.43 (1080p HDR), 0.36 to 0.46 (4K SDR), 0.98 to 1.07 (4K HDR) | yes, 4K HDR |
| Fixed monthly engine cost | | about $49 | new |

## Spec amendments

1. **Sources above 1080p do not run on the short video class.** Failed proof: Task 5 Step 4's short-class rule. At 4 vCPU and `medium`, 4K HDR converts at 0.27 times real time (three runs, all 0.27) and 4K SDR at 0.71; 10 minutes of 4K HDR would take 37 minutes against a 15-minute deadline, and not even 5 minutes fits the 12-minute budget. On 16 vCPU the same 4K HDR runs at 1.20. Amend §7.1: the handler answers `needs_long_class` for a source above 1080p on the short class, after the probe, as it does for one longer than the granted duration. For an iPhone clip the cost is about the same either way (a 2-minute 4K HDR clip: 1.07 cents per minute on short, 0.98 on long), and long finishes four times sooner.
2. **4K HDR costs more than decision 6 assumed.** Failed proof: Task 5 Step 5. One minute of 4K HDR costs 0.98 cents of engine time on the long class at `medium` (0.81 at `veryfast`), against "at most about 0.6 cents"; 1080p costs 0.21 and 4K SDR 0.36. Both of Paul's iPhone clips are HDR, one of them 4K. Amend decision 6 with one of: (a) a video minute above 1080p counts twice against the allowance; or (b) keep one weight and accept about 1 cent per 4K HDR minute. I recommend (a). This one is Paul's decision.

3. **Two hours of 1080p HDR does not fit the long class.** Failed proof: Task 5 Step 4's `video_max`. 1080p HDR (the iPhone's default recording) converts at 2.71 times real time on 16 vCPU at `medium`, so the rule gives 86.6 minutes, 75 rounded down; two hours would take 44 minutes of encoding alone, past the 40-minute budget though inside the 50-minute deadline. 1080p SDR converts at 5.85 and allows the full 2 h. Amend §7.1 with one of: (a) `video_max` 75 min for every source up to 1080p; or (b) `video_max` 2 h for SDR and 75 min for HDR, which the probe already knows from `color_transfer`. I recommend (b): it keeps two hours for SDR sources.

## Safari checks (Paul)

Steps and links are given to Paul directly; the page is at `mediaspike.bab.dev.oncarlos.com` under a private path, and stays up until 2026-11-27 at the latest. Two things wait on him: whether the HDR posters and clips read right beside his originals on his iPhone (Task 5 Step 3, Review Focus 2), and the playback matrix above (Task 7 Step 3, Review Focus 3). Until then the HDR chain's look and the browser matrix are open; if the colours read wrong, the fallback is to refuse HDR with `unsupported_hdr` (Task 5 Step 3).

## How this run differs from plan 1 and the scope

- The foreign-credential endpoint drill (Task 4 Step 3) did not run: there is no profile in an unrelated account yet. Nothing for it was made, and nothing of it needs cleaning.
- The probe image was rebuilt once to add `heartbeat`, because ECS's `stoppedAt` could not answer Step 9. The scope's probe image covers it.
- The store bucket gained the production CORS rule for the playback app's origin (Task 7), so hls.js reads the bucket as it would a real store.
- The short-class 1080p cells ran on a 9 min 30 s cut, because the 10-minute cut was 70 ms over the granted duration and was refused (shown above).
- Short-class 4K cells ran on 2-minute cuts, so the 4 vCPU speed is a steady-state figure rather than a 2-second clip's.
- The short audio class ran on a 1 h 55 min MP3 and a 45 min WAV: the 8-hour files are over its 2-hour grant and its 256 MiB pick limit.
- The playback video is the real codec's output at its built-in `veryfast`, not `medium`: the container and playlist are the same.
- `scripts/media-endpoint-drill.sh` was not run, so no `restore` was needed.

## Cleanup

Done on 2026-11-20, 07:10 to 07:35 UTC, in scope.md's order:

1. The endpoint drill never ran, so there was no run directory to restore.
2. Every image in `mediaspike` deleted (4 digests).
3. DNS Firewall association mutation protection turned off, then `tofu destroy` of the scratch root: 66 resources destroyed, the builder with them.
4. Every `mediaspike-*` task definition revision deregistered and deleted (28 revisions, now `DELETE_IN_PROGRESS`, which ECS finishes on its own).
5. Paul's inbox (`~/.cache/mediaspike/`) and the scratch (`$TMPDIR/mediaspike/`) removed by exact path.

Verified afterwards: the five roles (`mediaspike-execution`, `-conversion`, `-reaper`, `-console`, `-builder`) answer `NoSuchEntity`, as does the builder's instance profile; no `mediaspike` managed policy; no log group under `/carlos/mediaspike` or `/aws/lambda/mediaspike`; no `mediaspike` repository; the cluster is `INACTIVE`; the builder is terminated and its volume gone; the VPC, its four endpoints and its security group rules answer `NotFound`; no Lambda, EventBridge rule, DNS Firewall rule group or domain list; the results bucket answers 404. The tagging API still lists some deleted resources for a while after deletion; each was checked directly.

**Still up, on purpose:** the store bucket `carlos-store-mediaspike-43e619`, pruned to the ten objects the playback page serves (32 MB of outputs; Paul's sources are gone), and the dev app `mediaspike`. Both go after Paul's Safari checks, and on 2026-11-27 at the latest, when the page's presigned URLs expire: `carlos apps delete` for the app, `aws s3 rb --force` for the bucket.

**Left for Paul to decide:** the service-linked role `AWSServiceRoleForECS`, which ECS created on the first apply (2026-11-20 06:03:20 UTC). It did not exist in dev before.

Spend: about 2.70 US dollars, worked out from the measured task time and list prices (Cost Explorer lags a day). Fargate 2.43 (61.6 vCPU-hours over 105 tasks), interface endpoints 0.10, builder 0.08, S3 requests and transfer about 0.10. Cap: 100.
