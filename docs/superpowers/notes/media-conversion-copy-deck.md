# Media conversion copy deck

**Status:** APPROVED 2026-11-17 by the delegated Luna copy pass (Paul's standing delegation of plan copy, 2026-10-25): brief `LUNA-COPY-BRIEF-media-conversion.md`, result `LUNA-COPY-RESULT-media-conversion.md`, 15 rows changed and applied verbatim, with one controller override: `media.no_engine_in_region` ends "ask this deployment's operator" instead of "use a store in the conversion region", because a deployment's stores are all created in one region and a member cannot choose another. Luna's one flag (label "Media minutes" versus "Media") kept "Media minutes"; Paul may still change it.

Every user-facing string that plan 2 of media conversion
(`docs/superpowers/plans/2026-11-16-media-conversion-plan-2-console.md`)
writes in Tasks 3 to 11. Implementers copy strings from this file, never
from the plan.

**Status:** DRAFT after the UX pass, awaiting copy review. Spec:
`docs/superpowers/specs/2026-11-16-video-conversion-design.md` (§5.2 the
door, §5.3 the job row, §5.6 uploads, §7 limits and the allowance, §11 A1).

**Mockup:** `docs/superpowers/notes/media-conversion-usage-mockup.html`, the
billing page in the console mockup kit's shell: a member's usage list with
the new row at the warning level, an owner's Media pack row over the
allowance, and the same row at twice the allowance. Checked at 390 px and
1280 px, light and dark.

CLI and JSON errors are lower case with no trailing full stop. Browser
strings are sentence case and use curly quotes. `%d` and `%s` are filled by
code; each section says with what.

## Door refusals (JSON `{"error", "code"}`)

The code is the JSON `code`; the deck key is how `mediaText` finds the
message.

Placeholders: `media.no_store` is (app, app). `media.store_unverified` is
(one `media.check.*` phrase). `media.no_engine_in_region` is (engine
region, store region). `media.source_too_large` is (object size, preset,
preset maximum), sizes as the billing page writes them (`billingBytes`:
`52.1 GB`, `40 GB`). `cli.cap.media_minutes` is (allowance minutes charged
this month, monthly limit). `media.busy_account` is the per-account active
limit; `media.rate` the per-minute limit (the exact wait is in
`Retry-After`).

| Key | Code (status) | Message |
|---|---|---|
| `media.claims_console` | `claims_console` (503) | `media conversion and browser uploads are not available on this console while it runs in host-claim mode. ask this deployment's operator` |
| `media.not_configured` | `not_configured` (503) | `media conversion is not set up on this deployment. ask this deployment's operator` |
| `media.bad_key` | `bad_key` (400) | `name the source object, as in {"key": "uploads/a1b2.mov"}. a key is at most 512 bytes, has no control characters and no "." or ".." segment, and is not under derived/` |
| `media.unknown_preset` | `unknown_preset` (400) | `preset is video-720p or audio-aac` |
| `media.unknown_class` | `unknown_class` (400) | `class is short or long` |
| `media.no_store` | `no_store` (409) | `%s has no object store yet. create one with carlos store create --app %s` |
| `media.store_unverified` | `store_unverified` (409) | `this store cannot be used for conversion or browser uploads: %s. ask this deployment's operator to fix that, then try again` |
| `media.no_engine_in_region` | `no_engine_in_region` (409) | `conversion runs in %s, but this store is in %s. ask this deployment's operator` |
| `media.store_writes_denied` | `store_writes_denied` (402) | `this store refuses new objects because the account is past its storage allowance. delete objects or add storage, then try again` |
| `media.source_not_found` | `source_not_found` (404) | `there is no object at that key` |
| `media.source_unreadable` | `source_unreadable` (409) | `that object cannot be read for conversion. a scan may have found it infected` |
| `media.source_empty` | `source_too_large` (413) | `that object is empty` |
| `media.source_too_large` | `source_too_large` (413) | `that object is %s. %s converts sources up to %s` |
| `media.engine_misconfigured` | `engine_misconfigured` (503) | `the conversion engine failed its safety checks, so this conversion does not start. ask this deployment's operator` |
| `cli.cap.media_minutes` | `plan_limit` (402) | `this account has used %d media minutes this month, twice its monthly limit of %d. new conversions start again on the 1st of the UTC month. to convert sooner, buy a media pack or move to a larger plan` |
| `media.busy_account` | `too_many_jobs` (429) | `this account already has %d conversions waiting or running. wait for one to finish` |
| `media.queue_full` | `queue_full` (503) | `the conversion queue is full. try again in a minute` |
| `media.rate` | `rate_limited` (429) | `this account has asked for more than %d conversions in a minute. try again in a moment` |
| `media.job_not_found` | `job_not_found` (404) | `this app has no conversion with that id` |

### Store checks (`media.check.*`)

One phrase fills `media.store_unverified`, named by the first failing check
of `storecfg.Verify`. They begin "its bucket" because they follow "this
store cannot be used ...:".

| Key | Phrase |
|---|---|
| `media.check.name` | `its bucket is not named the way this deployment names buckets` |
| `media.check.owner` | `its bucket belongs to another AWS account` |
| `media.check.region` | `its bucket is in another region` |
| `media.check.encryption` | `its bucket does not use SSE-S3 encryption, which conversion needs` |
| `media.check.versioning` | `its bucket is versioned` |
| `media.check.policy` | `its bucket has a bucket policy this platform did not write` |
| `media.check.lifecycle` | `its bucket has a lifecycle rule this platform did not write` |
| `media.check.cors` | `its bucket has a CORS rule this platform did not write` |

## Job errors (a failed job's `error.message`)

The message always comes from this table by code, never from the result
object. Placeholders: `source_too_long` and `needs_long_class` take the
limit as `mediaDuration` writes it (`2 hours`, `30 minutes`, `10 minutes`);
`source_dimensions` takes the maximum as `3840x2160`; `source_frame_rate` takes the maximum frames a second. Codes
marked "door copy" reuse the door's message for the same code.
`source_too_long_hdr` is `source_too_long`'s message when the result's
source facts say HDR and not above 1080p; its placeholder is that
maximum (`75 minutes` by default). `needs_long_class_hi` has no placeholder: it is `needs_long_class`'s
message when the result's source facts are above 1080p, which the short
video class refuses whatever the length (spec §11 A7).

| Key | Message |
|---|---|
| `media.job.unsupported_container` | `the file is not a format conversion can read: MP4, MOV, 3GP, WebM or MKV; for audio, it also reads MP3, WAV, FLAC and Ogg` |
| `media.job.no_video` | `the file has no video track. convert it with the audio-aac preset` |
| `media.job.no_audio` | `the file has no audio track` |
| `media.job.unsupported_video_codec` | `the video codec is not one conversion can read: H.264, HEVC, VP8, VP9 or AV1` |
| `media.job.unsupported_audio_codec` | `the audio codec is not one conversion can read: AAC, Opus, Vorbis, MP3, FLAC or PCM` |
| `media.job.source_dimensions` | `the video is larger than %s` |
| `media.job.source_frame_rate` | `the video has more than %d frames a second` |
| `media.job.source_too_long` | `the file is longer than %s, the maximum for this preset` |
| `media.job.source_too_long_hdr` | `the HDR video is longer than %s, the maximum for HDR video up to 1080p` (approved, Luna pass 6) |
| `media.job.needs_long_class` | `the file is longer than %s, the most the short class converts. submit it again in the long class` |
| `media.job.needs_long_class_hi` | `the video is above 1080p, which only the long class converts. submit the same request again with "class": "long"` (approved, Luna pass 6) |
| `media.job.allowance_exceeded` | `this account's media allowance for the month does not cover this file. buy a media pack or move to a larger plan to convert it` |
| `media.job.unreadable` | `the file could not be read. it may be damaged or cut short` |
| `media.job.output_too_large` | `a converted file would be over 5 GB, the maximum for one output` |
| `media.job.unsupported_hdr` | `this kind of HDR video cannot be converted yet` |
| `media.job.source_changed` | `the object changed after it was submitted. submit it again` |
| `media.job.source_unreadable` | door copy (`media.source_unreadable`) |
| `media.job.source_not_found` | door copy (`media.source_not_found`) |
| `media.job.source_too_large` | door copy (`media.source_too_large`) |
| `media.job.grant_expired` | `the conversion ran past its one-hour window` |
| `media.job.deadline_exceeded` | `the conversion took longer than its time limit and was stopped` |
| `media.job.engine_failed` | `the conversion engine failed on this file. ask this deployment's operator` |
| `media.job.engine_unavailable` | `the conversion engine could not start. upload the file under a new key to try again` |
| `media.job.engine_lost` | `the conversion engine lost track of this job. upload the file under a new key to try again` |
| `media.job.store_changed` | `the store was replaced while this job waited. submit it again` |
| `media.job.store_writes_denied` | door copy (`media.store_writes_denied`) |

## Store teardown (browser)

The refusal a store destroy, an app purge or a seed finish gives while a
conversion is still stopping (Task 7). Placeholder: the app name.

| Key | Message |
|---|---|
| `media.retire_pending` | `Conversions for “%s” are still stopping. Try again in a minute.` |
| `media.retire_pending_account` | `This account’s conversions are still stopping. Try again in a minute.` |

## Browser uploads (`carlos store uploads`, JSON)

Placeholder: `uploads.bad_origin` is the origin as given (`%q`).

| Key | Code (status) | Message |
|---|---|---|
| `uploads.not_configured` | `uploads_not_configured` (503) | `browser uploads are not set up on this deployment` |
| `uploads.bad_origin` | `bad_origin` (400) | `%q is not an origin uploads accept. use https:// and a host, or http://localhost:<port>` |
| `uploads.too_many_origins` | `too_many_origins` (400) | `uploads accept at most 8 origins` |
| `uploads.no_hosts` | `no_hosts` (409) | `this app has no ready platform hostname yet. name the origins with --origin` |

The host-claim refusal is `media.claims_console`; `no_store` and
`store_unverified` are the door's.

## The allowance (billing page, notices, plan cap)

Placeholders: `limit.media` is the limit through `billingCount` (`1,000`).
`usage.media` is (used, limit), both through `billingCount`, in
`billingCopy` and in `planNoticeCopy` (where `usagePhrase` needs a
`capMedia` case to group the digits). `banner.media_over` and
`cli.media_over` are (usage text, the 1st of next month as `2 January
2006`). The PDF siblings fill `%d` and print `2000`; media groups digits
because its plan values reach `12,000`.

| Key | Text |
|---|---|
| `usage.label.media` | `Media minutes` |
| `limit.media` | `%s media minutes a month` |
| `usage.media` | `%s of %s media minutes this month` |
| `banner.media_over` | `This account is over its media allowance: %s. At twice the allowance, new conversions are refused until %s. Buy a media pack or move to a larger plan for more.` |
| `cli.media_over` | `this account is over its media allowance: %s. at twice the allowance, new conversions are refused until %s. buy a media pack or move to a larger plan for more` |
| `banner.media_refused` | `This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan.` |
| `cli.media_refused` | `this account has used twice its media allowance this month. new conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan` |
| `email.media_over` | `- This account is over its media allowance: %s. At twice the allowance, new conversions are refused until %s. Buy a media pack or move to a larger plan for more.` (approved, Luna pass 2) |
| `email.media_refused` | `- This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it buys a media pack or moves to a larger plan.` (approved, Luna pass 2) |
| `jobs.label.media_pass` | `Media conversion` (approved, Luna pass 2) |
| `system_media.forbidden` (403) | `media status needs a deployment operator (CARLOS_SYSTEM_OPERATORS or CARLOS_STORE_OPERATORS)` (approved, Luna pass 2) |
| `cli.system_media.check_error` | `check    %-17s could not be read (%s), so these jobs wait` (approved, Luna pass 2) |

The two `email.` rows (added in Task 6 fix round 1, approved in Luna pass 2)
are the owners' notice email lines for the same two states. Without them
the email fell back to the generic `email.over`, "Nothing changes until",
while the door already refuses at twice the allowance. They are the
banner rows as email list items, `email.media_over` with the same
placeholders as `banner.media_over`.

The warning uses the existing `banner.warn` and `cli.warn` with
`usage.media`. The pack's own row label is `plans.Capitalise("media")`,
"Media", and its line is the existing `pack.adds` with `limit.media`.

## CLI output

Labels are padded to nine columns. Every line fits 80 columns except
`prefix`, which prints the output key prefix whole so it can be copied (a
terminal wraps it). An `error` message longer than the line wraps at 80
columns under the nine-column indent. Sizes are the CLI's `humanBytes`;
durations are Go durations rounded to the second. Trailing spaces are
trimmed.

### `carlos media convert` and `carlos media status`

| Key | Line |
|---|---|
| `cli.media.id` | `id       %s` |
| `cli.media.state` | `state    %s` |
| `cli.media.state_failed` | `state    failed (%s)` (the error code) |
| `cli.media.error` | `error    %s` (the deck message) |
| `cli.media.next` | `next     carlos media status %s --app %s` (no `--wait`, job not settled) |
| `cli.media.source` | `source   %s, %s` (duration, `1920x1080`) or `source   %s` (no video) |
| `cli.media.prefix` | `prefix   %s` |
| `cli.media.output` | `output   %-10s  %-7s  %s` (file name, size, `1280x720` or nothing) |

With `--wait`, a `state` line is printed each time the state changes.

```
$ carlos media convert uploads/a1b2.mov --app shop
id       3f9a0c2e7b1d4a6f8e0c2b4d6f8a0c1e
state    queued
next     carlos media status 3f9a0c2e7b1d4a6f8e0c2b4d6f8a0c1e --app shop
```

```
$ carlos media convert uploads/a1b2.mov --app shop --wait
id       3f9a0c2e7b1d4a6f8e0c2b4d6f8a0c1e
state    queued
state    running
state    done
source   1m42s, 1920x1080
prefix   derived/uploads/a1b2.mov/9b2cf535f27731c974343645a3985328/video-720p/4f1c0e9a7b2d4c6e8f0a1b3c5d7e9f01/
output   video.mp4   21.4MB   1280x720
output   video.m3u8  1.1KB
output   poster.jpg  96.0KB   1280x720
```

```
$ carlos media convert uploads/c4d9.m4a --app shop --preset audio-aac --wait
id       a07e5c3b1d9f7e5c3a1b9d7f5e3c1a08
state    running
state    done
source   48m10s
prefix   derived/uploads/c4d9.m4a/1d7e9a3c5b7f9e1d3c5a7b9f1e3d5c7a/audio-aac/6b8d0f2e4a6c8e0b2d4f6a8c0e2b4d6f/
output   audio.mp4   44.3MB
output   audio.m3u8  6.2KB
output   peaks.json  3.8KB
```

```
$ carlos media convert uploads/b7c1.mov --app shop --wait
id       8d21f0a4c6e83b5d7f9a1c3e5b7d9f02
state    queued
state    running
state    failed (no_video)
error    the file has no video track. convert it with the audio-aac preset
```

```
$ carlos media status 5e0b7a9c1d3f5b7d9e1a3c5e7f9b1d03 --app shop
id       5e0b7a9c1d3f5b7d9e1a3c5e7f9b1d03
state    failed (unsupported_container)
error    the file is not in a format conversion reads: MP4, MOV, 3GP, WebM or
         MKV, and for audio also MP3, WAV, FLAC or Ogg
```

### `carlos system media status`

| Key | Line |
|---|---|
| `cli.system_media.engine` | `engine   configured in %s` |
| `cli.system_media.engine_off` | `engine   not configured` (and nothing more) |
| `cli.system_media.image` | `image    %s, built %s, ffmpeg %s` (digest to 19 characters, `sha256:` and 12 hex; date `2006-01-02`; version) |
| `cli.system_media.stale` | `warning  the image is %d days old. rebuild it and roll it out` (over 30 days) |
| `cli.system_media.check_ok` | `check    %-17s ok` (`video-720p/short`, ...) |
| `cli.system_media.check_refused` | `check    %-17s refused (%s), so these jobs do not start` |
| `cli.system_media.queued` | `queued   %d short, %d long` |
| `cli.system_media.running` | `running  %d short, %d long` |
| `cli.system_media.done` | `done     %d in the last 24 hours` |
| `cli.system_media.failed` | `failed   %d in the last 24 hours` |
| `cli.system_media.failed_by` | `failed   %d in the last 24 hours: %s` (codes by count, most first, as `no_video 2, engine_failed 1`) |

Healthy:

```
$ carlos system media status
engine   configured in eu-west-1
image    sha256:9f2c4e1a7b3d, built 2026-11-10, ffmpeg 7.1.2
check    video-720p/short  ok
check    video-720p/long   ok
check    audio-aac/short   ok
check    audio-aac/long    ok
queued   3 short, 0 long
running  2 short, 1 long
done     41 in the last 24 hours
failed   0 in the last 24 hours
```

A stale image and a refused check:

```
$ carlos system media status
engine   configured in eu-west-1
image    sha256:9f2c4e1a7b3d, built 2026-10-01, ffmpeg 7.1.2
warning  the image is 47 days old. rebuild it and roll it out
check    video-720p/short  ok
check    video-720p/long   ok
check    audio-aac/short   ok
check    audio-aac/long    refused (read_only), so these jobs do not start
queued   0 short, 0 long
running  1 short, 0 long
done     12 in the last 24 hours
failed   3 in the last 24 hours: no_video 2, engine_failed 1
```

Not configured:

```
$ carlos system media status
engine   not configured
```

### `carlos store uploads`

`enable` and `status` print the same block; `disable` prints `uploads  off`.

| Key | Line |
|---|---|
| `cli.uploads.on` | `uploads  on` |
| `cli.uploads.off` | `uploads  off` |
| `cli.uploads.origins` | `origins  %s` (comma separated) |
| `cli.uploads.default_note` | `note     these are the app's hostnames today. run enable again for new ones` (enable with no `--origin`) |
| `cli.uploads.rules_ok` | `rules    in place` |
| `cli.uploads.rules_cors` | `rules    changed: the CORS rule is not the one this platform wrote` |
| `cli.uploads.rules_lifecycle` | `rules    changed: the multipart cleanup rule is not the one this platform wrote` |

```
$ carlos store uploads enable --app shop
uploads  on
origins  https://shop.example.com, https://www.shop.example.com
note     these are the app's hostnames today. run enable again for new ones
rules    in place
```

```
$ carlos store uploads status --app shop
uploads  on
origins  https://shop.example.com, http://localhost:3000
rules    in place
```

```
$ carlos store uploads status --app shop
uploads  on
origins  https://shop.example.com
rules    changed: the CORS rule is not the one this platform wrote
```

```
$ carlos store uploads status --app shop
uploads  off
```

**Approved, Luna pass 3** (added in Task 9 fix round 1; brief
`LUNA-COPY-BRIEF-media-conversion-3.md`, result
`LUNA-COPY-RESULT-media-conversion-3.md`: four rows changed and applied
verbatim, the rest approved unchanged; the code reads them by key: root
`storeUploadsCopy`, console `mediaCopy`). Help and usage text is
`%s`-filled with the sub-verb where shown; `cli.uploads.unreadable` wraps
the decoder's error.

| Key | Text |
|---|---|
| `cli.uploads.usage` | `usage: carlos store uploads <enable\|status\|disable> --app <a> [flags]` (approved, Luna pass 3) |
| `cli.uploads.usage_enable` | `  enable --app <a> [--origin <o>]...` (approved, Luna pass 3) |
| `cli.uploads.usage_status` | `  status --app <a>` (approved, Luna pass 3) |
| `cli.uploads.usage_disable` | `  disable --app <a>` (approved, Luna pass 3) |
| `cli.uploads.usage_verb` | `usage: carlos store uploads %s --app <a> [--account <sqid-or-name>] [--console <origin>]` (approved, Luna pass 3) |
| `cli.uploads.flags` | `Flags: --account/--account-id to disambiguate, --console to pick a console.` (approved, Luna pass 3) |
| `cli.uploads.flag_app` | `app whose store accepts browser uploads` (approved, Luna pass 3) |
| `cli.uploads.flag_origin` | `origin for browser uploads: https:// followed by a host, or http://localhost:<port> (repeat up to 8 times)` (approved, Luna pass 3) |
| `cli.uploads.unreadable` | `store uploads: unreadable response: %w` (approved, Luna pass 3) |
| `cli.uploads.store_usage` | the `carlos store` usage entry: `  uploads <enable\|status\|disable> --app <a> [--origin <o>]...` then `docs.cli.store_uploads`, wrapped at the usage's 26-column indent (approved, Luna pass 3) |
| `audit.uploads_enable` | `enabled browser uploads from %s (cli)` (the origins, comma separated) (approved, Luna pass 3) |
| `audit.uploads_disable` | `disabled browser uploads (cli)` (approved, Luna pass 3) |

The `carlos store uploads` usage block is `cli.uploads.usage`, the three
`usage_*` lines, `docs.cli.store_uploads` and `cli.uploads.flags`.

## Docs headings in `docs/site/cli.md` (Task 10)

One sentence under each heading Task 10 adds. Task 11 drafts the media page
itself as `docs.media.*` rows in this file.

| Key | Text |
|---|---|
| `docs.cli.media` | `Convert an object from a terminal and follow the job. Apps call the same API with a Service token. See the Media conversion page.` |
| `docs.cli.media_convert` | `Starts converting one object, or shows the existing job when that object was already sent with the same preset and class. With --wait it follows the job until it is done or failed.` |
| `docs.cli.media_status` | `Shows a conversion's state, its output files once it is done, and why it failed if it did.` |
| `docs.cli.store_uploads` | `Lets browsers on the origins you name upload large files in parts straight to the app's store. With no --origin, it uses and prints the app's hostnames today. disable removes the rules again.` |
| `docs.cli.system_media_status` | `System operators (CARLOS_SYSTEM_OPERATORS) and store operators (CARLOS_STORE_OPERATORS) can run this read-only command. It shows whether the conversion engine is set up, how old its image is, whether each kind of job passes the engine's safety checks, and the queue.` |

## Luna pass 4 rows (Task 10 fix round 1), approved unchanged

User-facing strings Task 10 added that had no deck row. The code reads
them by these keys (`media_cli.go`). Until the pass, the text is the
author's proposal.

| Key | Text |
|---|---|
| `cli.media.usage` | `usage: carlos media <convert\|status> --app <a> [flags]` |
| `cli.media.usage_convert` | `usage: carlos media convert <key> --app <a> [--preset <p>] [--class <c>] [--wait] [--account <sqid-or-name>] [--console <origin>]` |
| `cli.media.usage_status` | `usage: carlos media status <id> --app <a> [--account <sqid-or-name>] [--console <origin>]` |
| `cli.media.flag_preset` | `preset is video-720p or audio-aac` (the text of `media.unknown_preset`) |
| `cli.media.flag_class` | `class is short or long` (the text of `media.unknown_class`) |
| `cli.media.flag_wait` | `follow the job until it is done or failed` |
| `cli.media.flag_console` | `console origin to act through (default: the only logged-in one)` |
| `cli.system_media.usage` | `usage: carlos system media status [--console <origin>]` |
| `cli.system_media.usage_line` | the `carlos system` usage entry: `       carlos system media status` |
| `cli.system_media.flag_console` | `console to act through (default: the only logged-in one)` |
| `cli.system_media.image_no_date` | `image    %s, build date unknown, ffmpeg %s` (the image's build date is missing or unreadable; the `image` check line says why; today's draft was `built -`) |

A failed job under `--wait` prints the deck's lines and exits 1 with no
extra message.

## Luna docs pass (Task 11), approved

**Pass 6, 2026-11-21** (spec §11 A7, the spike's values): brief
`LUNA-COPY-BRIEF-media-conversion-6.md`, result
`LUNA-COPY-RESULT-media-conversion-6.md`. Eight rows reviewed, here and
in "Job errors": five changed and applied, three approved unchanged
(`media.job.source_too_long_hdr`, `docs.media.limits.6`,
`docs.media.limits.8a`), no flags. One controller override:
`docs.media.allowance.3` keeps Luna's text and adds "a video the engine
never got to read counts as up to 1080p" after "at the same weights",
since a failed job with no probe facts is charged at weight 1 (A7,
"Charge"), and "the same weights" alone would say 2 for it.

**Pass 6b, 2026-11-21:** Astra round 1's second P2 found that row still
overstated failed-job charges (only a long video whose result says above
1080p is charged at 2). The row was redrafted and reviewed alone: brief
`LUNA-COPY-BRIEF-media-conversion-6b.md`, result
`LUNA-COPY-RESULT-media-conversion-6b.md`, one change applied verbatim,
no flags. It replaces pass 6's text and its override.

**Approved 2026-11-17** by the Luna docs pass (brief
`LUNA-DOCS-BRIEF-media-conversion.md`, result
`LUNA-DOCS-RESULT-media-conversion.md`): nine rows changed and applied
verbatim, with two controller overrides. `docs.media.example.6` names the
console as `https://console.example.com` instead of Luna's
`https://shop.example.com`, because the console is not the app's host.
`docs.media.uploads.8` keeps the original "One presigned `PUT` carries
up to 5 GB", because that limit is AWS-documented. Two of Luna's rows
change approved job messages, `media.job.engine_unavailable` and
`media.job.engine_lost` ("upload the file under a new key to try
again"), in the job table above and in `media_copy.go`. Per Luna's flag,
the plan values keep "As a starting point".

The media page, `docs/site/media-conversion.md`, is written from the
`docs.media.*` rows below, one row per heading, paragraph, list item and
table line, in page order; the page and the rows say the same thing word
for word. Code fences are marked and are not copy: the `text` walkthrough
is spec §5.7 verbatim. The two message tables (door refusals and job
errors) repeat the approved rows above verbatim and are not up for review;
the door table's `store_changed` row is `media.job.store_changed`, which
a repeated POST can answer while the store is being replaced. A changed
row is applied to the page verbatim.

| Key | Text |
|---|---|
| `docs.media.nav_blurb` | Turn an uploaded video or audio file into files for browser playback, and serve them from your app. |
| `docs.media.intro.1` | # Media conversion |
| `docs.media.intro.2` | A phone hands your app a video that won't play everywhere: HEVC in a `.mov`, 4K at 60 frames a second, turned on its side. Media conversion produces files for browser playback. Your app uploads the original to its own store, asks the console to convert it, and checks back until the job is done. The converted files land in the same store, and your app serves them like any other object. |
| `docs.media.what.1` | ## What you get |
| `docs.media.what.2` | `video-720p` is the default. It makes an H.264 video, with AAC sound when the source has audio, at most 1280 by 720 in either orientation and 30 frames a second. It never scales a video up, it applies the rotation, and it converts HDR to standard range. You get three files: |
| `docs.media.what.3` | - `video.mp4`, the video. It plays progressively with `Range` requests. |
| `docs.media.what.4` | - `video.m3u8`, an HLS playlist over that same file, for players that want a stream. |
| `docs.media.what.5` | - `poster.jpg`, a still from one second in, or from the middle of a shorter clip. |
| `docs.media.what.6` | `audio-aac` takes an audio file, or the first audio track of a video, and makes one AAC file. It raises or lowers the volume as a whole and never compresses the dynamics. You get `audio.mp4`, its playlist `audio.m3u8`, and `peaks.json`, a waveform of 1,000 peaks from 0 to 255 with the duration: |
| `docs.media.what.7` | (code: json fence, not copy) |
| `docs.media.what.8` | Both presets drop the original's metadata, location included. |
| `docs.media.what.9` | Conversion reads MP4, MOV, 3GP, WebM and MKV, and for audio also MP3, WAV, FLAC and Ogg. It can't convert encrypted media. If your app encrypts files on the device before uploading them, convert them on the device first. |
| `docs.media.example.1` | ## An example |
| `docs.media.example.2` | App `shop` on `shop.example.com` takes video uploads from the browser. Once, set up browser uploads and a Service credential. Then, for each upload, the app's server does four things: |
| `docs.media.example.3` | (code: text fence, not copy) |
| `docs.media.example.4` | Replace `<secret>` with the secret the second command prints. If your app already has a Service credential for PDFs or scanning, use that one. `$CARLOS_CONSOLE` is your console's origin and `<account>` is your account ID. |
| `docs.media.example.5` | Your app presigns the upload with its S3 library and the store credentials the platform gives it: `CARLOS_STORE_BUCKET`, `CARLOS_STORE_REGION`, `CARLOS_STORE_ACCESS_KEY` and `CARLOS_STORE_SECRET_KEY`. For a large file, use a multipart upload instead (see [Uploads from a browser](/docs/media-conversion#uploads-from-a-browser)). |
| `docs.media.example.6` | With your console at [https://console.example.com](https://console.example.com), step 2 is: |
| `docs.media.example.7` | (code: sh fence, not copy) |
| `docs.media.example.8` | Step 3 is a `GET` of `/api/cli/apps/{account}/shop/media/conversions/<id>` with the same header. When the job is done, the answer looks like this: |
| `docs.media.example.9` | (code: json fence, not copy) |
| `docs.media.example.10` | Save the output keys with the upload. Your app learns them only from this answer. |
| `docs.media.door.1` | ## Starting a conversion |
| `docs.media.door.2` | (code: http fence, not copy) |
| `docs.media.door.3` | The `POST` body names the object, `{"key": "uploads/a1b2.mov"}`. You can add `"preset": "audio-aac"` (the default is `video-720p`) and `"class": "long"` (see [Limits](/docs/media-conversion#limits)). A new job answers `202`. |
| `docs.media.door.4` | If the same object was already sent with the same preset and class, `POST` answers `200` with that job, whatever its state, and starts nothing. A failed job stays failed. To convert the file again, upload it under a new key. |
| `docs.media.door.5` | Poll with `GET`. A repeated `POST` also returns the job, but each one makes the console read your store's settings and check the object in your bucket again. |
| `docs.media.door.6` | The first time your app uses its store for conversion or browser uploads, the console checks the bucket. It must be named and owned the way this deployment names and owns buckets, be in the store's region, use SSE-S3 encryption, have versioning off, and carry no bucket policy, lifecycle rule or CORS rule the platform didn't write. A store made with `carlos store create` and left alone passes. A store that fails is refused with `store_unverified` and the check it failed, and is checked again on your next request. |
| `docs.media.door.7` | A console running in host-claim mode doesn't offer conversion or browser uploads. It refuses both with `claims_console`. |
| `docs.media.door.8` | These are the refusals. In the messages, `%s` and `%d` are filled in by the console. `429` and `503` refusals for a busy queue or account carry `Retry-After`: wait that many seconds before you try again. |
| `docs.media.door.9` | (table, columns Status / Code / Message: one row per code; every message is its approved deck row verbatim, door copy for job codes as that table says) |
| `docs.media.jobs.1` | ## Job states and errors |
| `docs.media.jobs.2` | A job is `queued` while it waits for a place, `running` while the engine works on it, then `done` or `failed`. A failed job's answer has an `error` with a `code` and a `message`: |
| `docs.media.jobs.3` | (table, columns Code / Message: one row per message; every message is its approved deck row verbatim, door copy for job codes as that table says. `source_too_long` and `needs_long_class` each have two rows, the second for `media.job.source_too_long_hdr` and `media.job.needs_long_class_hi`) |
| `docs.media.jobs.4` | Encrypted files fail as `unsupported_container`. For `needs_long_class`, send the same `POST` again with `"class": "long"`. That is a new job. |
| `docs.media.jobs.5` | While a `video-720p` job is running, the answer can include `percent`, a whole number from 0 to 99: how much of the video has been encoded. It is missing until encoding starts, and whenever the figure isn't available. Wait for `done` rather than for a number. (approved, Paul, 2026-12-24) |
| `docs.media.serving.1` | ## Serving |
| `docs.media.serving.2` | The playlist names the video by the relative URL `video.mp4`, and a player looks for it beside wherever the playlist came from. So serve the playlist from your app's own origin, next to a route for the MP4, for example `/media/<id>/video.m3u8` and `/media/<id>/video.mp4`. Never redirect the playlist. |
| `docs.media.serving.3` | The MP4 and the poster can go either way: proxy them from your app, passing the `Range` header through, or redirect to a presigned `GET`. The audio files work the same way. |
| `docs.media.uploads.1` | ## Uploads from a browser |
| `docs.media.uploads.2` | A browser can upload straight to your app's store once the store allows it: |
| `docs.media.uploads.3` | (code: sh fence, not copy) |
| `docs.media.uploads.4` | This lets those origins `GET`, `HEAD` and `PUT` to the bucket and read each part's `ETag`. It also adds a rule that removes multipart uploads left unfinished for a day. An origin is `https://` and a host with no wildcard, or `http://localhost:<port>` while you develop. You can name up to 8. With no `--origin`, the command uses the app's platform hostnames as they are now and prints them. It doesn't follow later changes, so run it again when they change. |
| `docs.media.uploads.5` | `carlos store uploads status --app shop` shows the origins and whether the bucket still has the rules. `disable` removes them. |
| `docs.media.uploads.6` | Once a store is verified, `carlos store uploads` owns its CORS rule and its rule for unfinished multipart uploads. If someone edits those on the bucket by hand, the next `enable` or `disable` overwrites the edit. |
| `docs.media.uploads.7` | Native apps don't need any of this. The rules are only for browsers. |
| `docs.media.uploads.8` | One presigned `PUT` carries up to 5 GB. Above that the upload must be multipart, and for anything over a few hundred megabytes from a phone it should be: |
| `docs.media.uploads.9` | 1. Your server starts a multipart upload for the key and presigns an `UploadPart` URL for each part. Every part but the last must be at least 5 MiB. |
| `docs.media.uploads.10` | 2. The browser `PUT`s each part to its URL and reads the `ETag` header from each answer. |
| `docs.media.uploads.11` | 3. The browser sends the part numbers and ETags to your server, which completes the upload. |
| `docs.media.uploads.12` | 4. Your server sends the `POST` for that key. |
| `docs.media.uploads.13` | If the browser gives up, your server can abort the upload. If nobody does, the bucket removes it after a day. |
| `docs.media.deleting.1` | ## Deleting |
| `docs.media.deleting.2` | When your app deletes a source object, delete everything under `derived/<source key>/` too. The platform doesn't do it for you, and the outputs count toward your account's storage. |
| `docs.media.deleting.3` | Destroying a store, purging an app or deleting an account stops its conversions first. Until they have all stopped, the console refuses, for example with `Conversions for “shop” are still stopping. Try again in a minute.` If your app keeps sending conversions, pause its uploads before you destroy the store, or each try can find a new one running. |
| `docs.media.limits.1` | ## Limits |
| `docs.media.limits.2` | Each job runs in a class. By default the source's size picks it, and you can ask for `"class": "long"`: |
| `docs.media.limits.3` | \| Preset \| Short class is used for \| Short class converts up to \| Stops a short job after \| Stops a long job after \| |
| `docs.media.limits.4` | \| `video-720p` \| sources up to 1 GiB \| 10 minutes at or below 1080p \| 15 minutes \| 50 minutes \| | (approved, Luna pass 6)
| `docs.media.limits.5` | \| `audio-aac` \| sources up to 256 MiB \| 2 hours \| 10 minutes \| 50 minutes \| |
| `docs.media.limits.6` | A video above 1080p converts only in the long class. The short class refuses it with `needs_long_class`, however short it is. A long job converts up to the preset's maximum: | (approved, Luna pass 6)
| `docs.media.limits.7` | \| \| `video-720p` \| `audio-aac` \| |
| `docs.media.limits.8` | \| Length, sources up to 1080p \| 3 hours \| 8 hours \| | (approved, Luna pass 7; spec §11 A9, was 2 hours)
| `docs.media.limits.8a` | \| Length, HDR sources up to 1080p \| 75 minutes \| \| | (approved, Luna pass 6)
| `docs.media.limits.9` | \| Length, sources above 1080p \| 30 minutes \| \| |
| `docs.media.limits.10` | \| Source size \| 40 GiB \| 10 GiB \| |
| `docs.media.limits.11` | \| Largest picture, frame rate \| 3840x2160, 60 \| \| |
| `docs.media.limits.12` | Each converted file is at most 5 GB. |
| `docs.media.limits.13` | Fair use applies on every deployment. By default an account can have 20 conversions waiting or running, and send 30 a minute with bursts of 10. An account runs up to 2 short jobs and 1 long job at once, and the rest wait their turn. The deployment holds at most 200 waiting jobs. Your operator can change these numbers. |
| `docs.media.allowance.1` | ### The allowance |
| `docs.media.allowance.2` | Your deployment can give your account a monthly allowance of media minutes, shared by its apps. Where billing is on, the account's Billing page shows the allowance and how much you've used. A minute of video up to 1080p counts as 1 media minute, a minute of video above 1080p counts as 2, and a minute of audio counts as 0.1, so 10 minutes of audio is 1 media minute. | (approved, Luna pass 6)
| `docs.media.allowance.3` | A done job is charged for the length of its source: 1 media minute per minute for video up to 1080p, 2 for video above 1080p, and 0.1 for audio. A failed job is charged for the engine time it used: 1 media minute per minute for video, or 0.1 for audio. A failed long video job whose result says the video is above 1080p is charged at 2 media minutes per minute. If the engine loses the task record, the job is charged the full time it was allowed to run, at 1 media minute per minute for video or 0.1 for audio. A job that never starts is uncharged. While a job runs, the most it could cost is held against the allowance. A long video job is held at 2 media minutes per minute because nothing is known of the picture until the engine reads the file. | (approved, Luna pass 6b)
| `docs.media.allowance.4` | As with other monthly limits, the account's owners get a warning at 80% of the limit. At twice the monthly limit, new conversions are refused with `402` until the 1st of the UTC month, or until the account buys a media pack or moves to a larger plan. A job can also fail `allowance_exceeded` when what's left of the allowance won't cover the file. See [Plans](/docs/plans). |
| `docs.media.residency.1` | ## Where conversion runs |
| `docs.media.residency.2` | Conversion runs in your store's region: the engine reads the source from your store and writes the outputs back to it there. A store in a region with no conversion engine is refused with `no_engine_in_region`. It is never converted somewhere else. |

### Plans page and README (`docs.plans.media.*`, `docs.readme.media`)

`docs.plans.media.packs` is Task 6's change to the existing sentence at
`docs/site/plans.md:35` (the added words are "and media minutes"). The
starting-point plan values in `docs.plans.media.allowance` are the spec's
decision 6 written as operator guidance, because no catalog in the tree
carries them yet (plan 3 writes it); the pack's price is left out.

| Key | Text |
|---|---|
| `docs.plans.media.packs` | Every account without a plan of its own is on `default_plan`. Packs may only raise counts and sizes: apps and instances, disk, storage, email, bandwidth and media minutes. A ceiling is the most any plan with packs can reach. |
| `docs.plans.media.allowance` | Set `media_minutes_month` to give your account a monthly allowance of media minutes for [media conversion](/docs/media-conversion), shared by its apps. A minute of video up to 1080p counts as 1, a minute of video above 1080p as 2, and a minute of audio as 0.1. A value of 0 means no monthly limit. As a starting point: 30 on a free plan, 600 on a personal plan, 1,200 on a community plan and 12,000 on a business plan, with a pack that adds 1,000. With no catalog, `account_minutes` in `CARLOS_MEDIA_LIMITS` sets one allowance for every account. | (approved, Luna pass 6)
| `docs.plans.media.caps_intro` | Once an hour the console compares each account's usage with its limits, for seven caps: (was "six caps") |
| `docs.plans.media.caps_item` | - media minutes this month. (the item before it, "PDFs rendered this month", now ends with a semicolon) |
| `docs.plans.media.caps_source` | The figures come from what the console already records: its own app list, the monthly usage statements, the daily storage sweep, the mail counts, completed PDF requests and media conversions. A cap whose limit is 0 is skipped. |
| `docs.plans.media.grace_month` | - the rest of the UTC month for bandwidth, awake hours, PDFs and media minutes. |
| `docs.plans.media.ceiling` | - **Media minutes.** At twice your account's monthly media allowance, new conversions are refused with `402` until the 1st of the UTC month, or until you buy a media pack or move to a larger plan. This does not wait for notice. Conversions already running finish. |
| `docs.plans.media.notice` | Apart from the ceilings above (email, storage, bandwidth, PDFs and media minutes at twice their limits), whatever acts after grace starts only once grace has ended and an owner received notice at least 3 days earlier. (only the parenthesis changed) |
| `docs.readme.media` | For video and audio, [media conversion](docs/site/media-conversion.md) runs in the region of the app's store, and a store in a region with no conversion engine is refused rather than converted elsewhere. (README.md, after the PDF service sentence) |

### LiveKit live streams page (spec §11 A9)

`docs/site/live-streams-bring-your-own-livekit.md`, carried onto this
branch from `docs-live-byo-livekit` (its own Luna pass:
`LUNA-DOCS-BRIEF-live-byo-livekit.md`). Only the rows A9 changes are here,
approved by Luna pass 7 (`LUNA-COPY-BRIEF-media-conversion-7.md`, result
`LUNA-COPY-RESULT-media-conversion-7.md`), applied verbatim.

| Key | Text |
|---|---|
| `docs.livekit.convert.2` | Ask for `"class": "long"` when the recording is longer than 10 minutes. A short job converts up to 10 minutes and reports `needs_long_class` for anything longer. A video track above 1080p also needs the long class. A long job converts up to 3 hours of SDR video at or below 1080p. LiveKit Cloud limits a room-composite file to 3 hours. A room composite recording is 720p SDR at 30 frames a second, with Opus sound, unless you ask for other encoding options. Media conversion reads that MP4. | (approved, Luna pass 7; A9, was "up to 2 hours")
| `docs.livekit.unsupported.long` | (removed by A9: the "Not yet supported" item "Converting recordings longer than 2 hours", which told streamers to stop and restart a recording before 2 hours) |

## The engine binary (plan 3)

**Approved 2026-11-19** by Luna pass 5, every row from here to the end of
this file (briefs `LUNA-COPY-BRIEF-media-conversion-5.md` and
`LUNA-DOCS-BRIEF-media-conversion-5.md`, results
`LUNA-COPY-RESULT-media-conversion-5.md` and
`LUNA-DOCS-RESULT-media-conversion-5.md`). Changed and applied verbatim:
`engine.encode.failed_unlogged`, `engine.selftest.reason.tls`,
`image.base.refused` and `engine.aws.rejected` (which now lists the
retryable form the code already printed); in the docs, the media-engine
and modules READMEs, the image README, the region-host fleet move section
and the two region-host `description`s. Three flags were facts, settled
against the code in the rows: `image.http`'s `GET %s`,
`engine.aws.cause.no_credentials` (a follow-up) and
`console.media.retry_refused`'s `%v`. One paragraph of `image.readme`
waits for Paul.

Operator-facing text from `cmd/carlos-media`, the engine image's one
binary. The usage line reaches a task's log only when the binary is
started wrongly; the `codec` lines are the task's log, and never carry a
URL, a header, a credential or the payload. The `deadline` command
prints nothing.

| Key | Text |
|---|---|
| `engine.usage` | `usage: carlos-media <deadline\|codec\|selftest\|drill\|version>` (approved, Luna pass 5; plan 3 Task 1) |
| `engine.codec.payload_refused` | `codec: payload refused: %s` (approved, Luna pass 5; plan 3 Task 2). `%s` is one of `engine.codec.payload.*`, never a value from the payload |
| `engine.codec.payload.none` | `no payload` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.too_long` | `payload is over the override limit` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.undecodable` | `payload does not decode as a payload` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.trailing` | `payload has data after the object` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.no_cap` | `payload has no source byte cap` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.no_expiry` | `payload has no grant expiry` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.payload.shape` | `payload does not have the payload's shape` (approved, Luna pass 5; plan 3 Task 2 fix 1). Any refusal by `Payload.Validate`, whose own reason is not logged |
| `engine.codec.scratch` | `codec: scratch directory unusable: %s` (approved, Luna pass 5; plan 3 Task 2). `%s` is the system's error for a path under the scratch directory |
| `engine.codec.grant_expired` | `codec: the grant has expired; no result is written` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.failed` | `codec: failed: %s` (approved, Luna pass 5; plan 3 Task 2). `%s` is the job error code |
| `engine.codec.stopped` | `codec: stopped: %s` (approved, Luna pass 5; plan 3 Task 2). `%s` is Go's context error. Since Task 6, the line of a SIGTERM (ECS stopping the task): the codec exits 143 and writes no result |
| `engine.download.resume` | `source download: broke after %d bytes; resume %d of %d` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.download.gave_up` | `source download: broke %d times; giving up` (approved, Luna pass 5; plan 3 Task 2) |
| `engine.codec.source_unopenable` | `codec: the downloaded source cannot be read: %s` (approved, Luna pass 5; plan 3 Task 3). `%s` is the system's error for the scratch source path |
| `engine.probe.failed` | `codec: ffprobe failed: %q` (approved, Luna pass 5; plan 3 Task 3). `%q` is the last 4 KiB of ffprobe's stderr at `-loglevel error`, quoted so it stays one line |
| `engine.probe.timeout` | `codec: ffprobe did not finish in time` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.unusable` | `codec: ffprobe's answer is over %d bytes` (approved, Luna pass 5; plan 3 Task 3). `%d` is 1048576 |
| `engine.probe.unparsable` | `codec: ffprobe's answer is unusable: %s` (approved, Luna pass 5; plan 3 Task 3). `%s` is one of `engine.probe.reason.*` |
| `engine.probe.reason.not_json` | `not ffprobe's JSON` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.reason.trailing` | `data after ffprobe's JSON` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.reason.negative` | `stream %d has a negative field` (approved, Luna pass 5; plan 3 Task 3). `%d` is the stream's index |
| `engine.probe.reason.preset` | `unknown preset` (approved, Luna pass 5; plan 3 Task 3 fix 1). Never reached through `Run`: sniff refuses an unknown preset first |
| `engine.probe.reason.rate` | `stream %d avg_frame_rate: not a rational of non-negative integers`, and the same with `r_frame_rate` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.reason.rotate` | `stream %d rotate tag is not an integer` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.reason.duration` | `format duration: not a duration`, `stream %d duration: not a duration` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.probe.no_duration` | `codec: the source has no duration in its header or its packets` (approved, Luna pass 5; plan 3 Task 3) |
| `engine.child.failed` | `codec: child process: %s: %s`, or without the second `%s` (approved, Luna pass 5; plan 3 Task 3). The first `%s` is one of `cannot become a subreaper`, `no pipe`, `cannot start <binary path>`, `the child outlived SIGKILL`, `descendants outlived the cleanup`, `a pipe stayed open`, `wait failed`; the second is the system's error |
| `engine.child.unsupported` | `codec: child processes need Linux` (approved, Luna pass 5; plan 3 Task 3). Only off Linux, where the handler never runs |
| `engine.encode.failed` | `codec: ffmpeg (%s) failed: %q` (approved, Luna pass 5; plan 3 Task 4). `%s` is one of `video`, `poster`, `poster from the first frame`, `audio`, `peaks` (Task 5); `%q` is the last 4 KiB of ffmpeg's stderr at `-loglevel error`, quoted so it stays one line |
| `engine.encode.failed_unlogged` | `codec: ffmpeg (%s) failed; its diagnostics are not logged` (approved, Luna pass 5; plan 3 Task 5). `%s` is `loudness` or `output meter` (fix 1): those passes run at `-loglevel info`, where ffmpeg prints the input's tags, so none of their stderr is logged (preflight F19) |
| `engine.encode.killed` | `codec: ffmpeg (%s) was killed by SIGKILL, likely out of memory` (approved, Luna pass 5; plan 3 Task 4). `%s` as `engine.encode.failed`, or `loudness` or `output meter` (Task 5) |
| `engine.encode.empty` | `codec: ffmpeg wrote no sample to %s` (approved, Luna pass 5; plan 3 Task 4). `%s` is `video.mp4`, `audio.mp4` or `peaks.raw` (Task 5) |
| `engine.encode.unusable` | `codec: %s: %s` (approved, Luna pass 5; plan 3 Task 4). The first `%s` is an output's name, `the output directory`, or (Task 5) `peaks.raw` or `the scratch tmp directory`; the second is the system's error, one of readFMP4's fixed reasons (a box type and a byte offset, never the file's bytes), or (Task 5) `not a regular file`, `fewer samples than the file's size`, `negative sample count`, `negative duration` |
| `engine.loudness.unmeasured` | `codec: ffmpeg (%s) gave no measurement: %s` (approved, Luna pass 5; plan 3 Task 5, fix 1). The first `%s` is `loudness` or `output meter`; the second is one of `engine.loudness.reason.*`, never the stderr |
| `engine.loudness.reason.none` | `no ebur128 summary` (approved, Luna pass 5; plan 3 Task 5, fix 1) |
| `engine.loudness.reason.fields` | `the ebur128 summary has no I or no true peak` (approved, Luna pass 5; plan 3 Task 5, fix 1) |
| `engine.loudness.reason.number` | `the ebur128 summary's I is not a number`, `the ebur128 summary's true peak is not a number` (approved, Luna pass 5; plan 3 Task 5, fix 1) |
| `engine.loudness.gain` | `codec: loudness %.1f LUFS, true peak %.1f dBTP, measurable %t; gain %.2f dB` (approved, Luna pass 5; plan 3 Task 5, fix 1: one decimal, the meter's). Numbers only: the measurement and the gain the first encode uses |
| `engine.loudness.over_ceiling` | `codec: audio.mp4 peaks %.2f dB over the %.1f dBTP ceiling; encoding again at %.2f dB` (approved, Luna pass 5; plan 3 Task 5, fix 1). The excess (true peak plus 0.05 over -1.5), the ceiling, and the second encode's gain |
| `engine.loudness.still_over` | `codec: audio.mp4 still peaks %.2f dB over the ceiling after the second encode; kept` (approved, Luna pass 5; plan 3 Task 5, fix 1). Never a third encode |
| `engine.encode.scratch_full` | `codec: ffmpeg (%s) failed with the scratch disk full` (approved, Luna pass 5; plan 3 Task 6). `%s` as `engine.encode.failed`; the job fails `engine_failed`, not `unreadable` |
| `engine.encode.no_frame` | `codec: ffmpeg wrote no frame to %s` (approved, Luna pass 5; plan 3 Task 6). `%s` is `poster.jpg` |
| `engine.version.unknown` | `codec: ffmpeg's version cannot be read; the result names none` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.collect.refused` | `codec: output %s refused: %s` (approved, Luna pass 5; plan 3 Task 6). The first `%s` is an output's name or `the output directory`; the second one of `a symlink`, `not a regular file`, `not a regular file when opened`, `not a directory`, `not the file checked before the open`, `not the directory checked before the open`, `has %d links`, `empty`, `over its %d-byte bound`, `not an output name`, `no file status`, `cannot be read: %s`, `cannot be opened: %s` (the system's error number's text), `collecting outputs needs Linux` |
| `engine.upload.retry` | `codec: the upload of %s broke; retry %d of %d` (approved, Luna pass 5; plan 3 Task 6). `%s` is an output's name or `the result` |
| `engine.upload.gave_up` | `codec: the upload of %s broke %d times; giving up` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.upload.exists` | `codec: the store already holds %s` (approved, Luna pass 5; plan 3 Task 6). A 412 on the first attempt |
| `engine.upload.exists_after_retry` | `codec: the store holds %s after a broken attempt; reported with this upload's MD5` (approved, Luna pass 5; plan 3 Task 6, fix 1). The console then requires the object's ETag to equal that MD5 |
| `engine.upload.denied` | `codec: the store refused %s (403) before the grant's expiry` (approved, Luna pass 5; plan 3 Task 6, fix 1). More than a minute before it: the job fails `engine_failed` and the failure result is still written |
| `engine.upload.expired` | `codec: the store refused %s (403) at the grant's expiry` (approved, Luna pass 5; plan 3 Task 6, fix 1). Within a minute of it: exit 75, no result |
| `engine.upload.other_bytes` | `codec: the store's ETag for %s is not the MD5 of the bytes sent` (approved, Luna pass 5; plan 3 Task 6, fix 1) |
| `engine.upload.unhashable` | `codec: %s cannot be read to hash it: %s` (approved, Luna pass 5; plan 3 Task 6, fix 1). An output's name or `the result`, and the system's error number's text |
| `engine.upload.status` | `codec: the store answered %d to %s` (approved, Luna pass 5; plan 3 Task 6). The HTTP status and an output's name or `the result` |
| `engine.upload.mismatch` | `codec: the upload of %s does not match its transfer` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.upload.unbuildable` | `codec: a request for the store cannot be built` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.result.unmarshalable` | `codec: the result cannot be written as at most %d bytes of JSON` (approved, Luna pass 5; plan 3 Task 6). `%d` is 65536 |
| `engine.codec.done` | `codec: done; outputs and result written` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.codec.result_unwritten` | `codec: converted, but the result could not be written` (approved, Luna pass 5; plan 3 Task 6) |
| `engine.codec.error_unwritten` | `codec: the result naming %s could not be written` (approved, Luna pass 5; plan 3 Task 6). `%s` is the job error code |
| `engine.codec.unexpected` | `codec: an unexpected %T ends the job` (approved, Luna pass 5; plan 3 Task 6). `%T` is a Go error type, never its text |

### Image tool: `mediaimage` (plan 3 Task 8)

Operator-facing text from `cmd/mediaimage`, which builds and pushes the engine image. Its success output is a path or an image digest, on stdout.

| Key | Text |
|---|---|
| `image.usage` | `usage: mediaimage <lock\|build\|push> [flags]` (approved, Luna pass 5; plan 3 Task 8) |
| `image.error` | `mediaimage: %s`, the prefix of every failure on stderr (approved, Luna pass 5; plan 3 Task 8) |
| `image.flags` | `snapshot.debian.org timestamp, YYYYMMDDTHHMMSSZ`; `base image, docker.io/library/debian@sha256:<digest>`; `lock file to write`; `Debian archive keyring that authenticates the snapshot`; `directory that keeps downloads between runs`; `lock file`; `carlos-media built for linux/arm64`; `image creation time, RFC 3339`; `directory to write the OCI layout to`; `OCI layout written by build`; `image repository, <registry>/<repo>`; `release tag; each release has its own, never reused` (approved, Luna pass 5; plan 3 Task 8) |
| `image.lock.refused` | `bad lock file: line %d: %s`, the reason one of `the snapshot is not YYYYMMDDTHHMMSSZ`, `the base is not pinned by digest`, `the lock starts with # snapshot and # base`, `packages are not sorted`, `a package line has five columns`, `the size is not a positive number`, `the sha256 is not 64 hex digits`, `the url is not https`, `the package or version is empty`; `bad lock file: no packages`; `bad lock file: no ffmpeg package`; `bad lock file: --snapshot is not YYYYMMDDTHHMMSSZ`; `bad lock file: --out is required`; `bad lock file: --keyring must name a keyring file: %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.lock.unresolved` | `unresolved dependency: no package %s in the snapshot`; `unresolved dependency: %s depends on %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.base.refused` | `bad base image: %q is not <registry>/<repo>@sha256:<digest>`; `bad base image: no linux/arm64 image`; `bad base image: the image is %s/%s, want linux/arm64`; `bad base image: %d layers and %d diff ids`; `bad base image: layer type %s`; `bad base image: the base image has no var/lib/dpkg/status`; `bad base image: the registry asked for %q sign-in`; `bad base image: the registry's token address is not https` (approved, Luna pass 5; plan 3 Task 8) |
| `image.hash` | `sha256 mismatch: %s holds %s, want %s`; `sha256 mismatch: downloaded %s, want %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.deb.refused` | `bad deb: not an ar archive`; `bad deb: no %s member`; `bad deb: no control file`; `bad deb: the control file of %s says %s %s for %s`; `bad deb: a member header is damaged`; `bad deb: a member size is damaged`; `bad deb: a member is cut short`; `bad deb: %s is not a compression this tool reads` (approved, Luna pass 5; plan 3 Task 8) |
| `image.entry.refused` | `refused package entry: %s leaves the root`; `refused package entry: %s would delete files from a lower layer`; `refused package entry: hard link %s has no target in its package`; `refused package entry: %s is not a file, directory or link` (approved, Luna pass 5; plan 3 Task 8) |
| `image.conflict` | `conflicting paths: two packages ship different %s`; `conflicting paths: a package directory %s covers a base file`; `conflicting paths: a package entry %s covers a base directory` (approved, Luna pass 5; plan 3 Task 8) |
| `image.library` | `unresolved library: /%s needs %s`, joined by `; ` when there are several; `unresolved library: %s no longer ships %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.executable` | `missing executable: /%s is not an arm64 program` (approved, Luna pass 5; plan 3 Task 8) |
| `image.build.refused` | `--out, --binary and --cache are required`; `--created: %s`; `%s exists and is not an image layout` (approved, Luna pass 5; plan 3 Task 8) |
| `image.release.gpgv` | `gpgv is required to verify Debian's signatures: %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.release.refused` | `unauthenticated release: ` then one of `not one clearsigned message`, `text after the signature`, `a signature does not match`, `no good signature from a Debian archive key`, `gpgv wrote no signed content`, `not one release stanza`, `the SHA256 list is damaged`, `Date: %s`, `Valid-Until: %s`, `the release is %q, want %q`, `%s is dated after the snapshot`, `%s had expired at the snapshot`, `%s does not list %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.release.index` | `sha256 mismatch: %s %s is not the file its release names` (approved, Luna pass 5; plan 3 Task 8) |
| `image.privileged` | `setuid or setgid path in the image: %s`, the paths joined by `, ` (approved, Luna pass 5; plan 3 Task 8) |
| `image.tls_roots` | `carlos-media embeds no TLS roots: %s does not link golang.org/x/crypto/x509roots/fallback, and the image has no CA bundle, so no transfer to S3 would verify`; `carlos-media embeds no TLS roots: %s names no Go build record: %s` (approved, Luna pass 5; branch review round 1) |
| `image.toolchain` | `wrong Go toolchain: mediaimage runs on %s, releases use %s`; `wrong Go toolchain: %s was built with %s, releases use %s`; `wrong Go toolchain: %s names no Go version: %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.location` | `the registry pointed outside itself: %s://%s`; `the registry pointed outside itself: an upload answer has no Location`; `the registry pointed outside itself: an upload Location does not parse`; `the registry pointed outside itself: more than %d redirects` (approved, Luna pass 5; plan 3 Task 8) |
| `image.push.refused` | `push refused: CARLOS_REGISTRY_PASSWORD is not set`; `push refused: --tag must be a release tag`; `push refused: --repo must be <registry>/<repo>`; `push refused: the layout holds %d manifests` (approved, Luna pass 5; plan 3 Task 8) |
| `image.push.tag` | `tag already holds another image: %s is %s, this image is %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.push.digest` | `the registry holds a different image: %s after the push, want %s` (approved, Luna pass 5; plan 3 Task 8) |
| `image.http` | `%s: HTTP %d`, the operation one of `GET %s` (a public package URL from the lock or the snapshot, or a registry path; never a credential), `read manifest %s`, `check blob`, `start upload`, `upload`, `finish upload`, `write manifest`. The registry's own answer is never repeated (approved, Luna pass 5; plan 3 Task 8) |
| `image.readme` | The whole of `deploy/media-image/README.md` (approved, Luna pass 5; plan 3 Task 8), except the paragraph on who runs the weekly lock (“The weekly run belongs to…”), still pending: Paul picks an amadan or a Paseo schedule |

### Rollout checks: `selftest`, `drill` and the endpoint drill script (plan 3 Task 7)

Operator-facing text the rollout reads (R2-R4): one-off tasks' logs and
the drill script's terminal. Every line is fixed words, numbers, an
environment variable's name, a host name, an address the operator typed
or an output's name: never a credential, a URL or a header. `%s` and
`%d` are what each row says. All rows are approved, Luna pass 5.

| Key | Text |
|---|---|
| `engine.selftest.usage` | `usage: carlos-media selftest <video\|audio>` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.selftest.pass` | `PASS %s` (approved, Luna pass 5; plan 3 Task 7). `%s` is a case: `tls-roots` (first in both selftests; branch review round 1), `video-1080p`, `video-portrait-rotated`, `video-pq-4k`, `video-location-tag`, `audio-voice-webm-live`, `audio-silent-wav`, `audio-mp3-cover-art` |
| `engine.selftest.fail` | `FAIL %s: %s` (approved, Luna pass 5; plan 3 Task 7). A case and one of `engine.selftest.reason.*` |
| `engine.selftest.no_scratch` | `FAIL selftest: no directory in the scratch: %s`, `FAIL selftest: no local store: %s` (approved, Luna pass 5; plan 3 Task 7). The system's error number's text |
| `engine.selftest.reason.*` | `no case directory: %s`; `ffmpeg could not make the source: %s`; `the source cannot be read: %s`; `the source does not sniff: %s`; `the source does not probe: %s`; `no payload: %s`; `the conversion exited %d`; `the handler broke the presigned contract: %s` (`a request the store did not sign` or `a signed header missing or changed`); `the result is not a success result`; `converted %d ms of a %d ms source`; `%s: stored %d bytes, the result says %d`; `%s does not read as a fragmented MP4: %s`; `%s: no playlist: %s`; `%s is not the playlist of %s`; `the result gives %s as %dx%d, want %dx%d`; `poster.jpg is not a JPEG`; `poster.jpg is %dx%d, want %dx%d`; `video.mp4 does not probe: %s`; `video.mp4 is %s %dx%d (rotation %d, SAR %d:%d), want h264 %dx%d` (fix 1: as encoded, never scaled first); `peaks.json does not hold %d peaks`; `peaks.json has a peak outside 0 to 255`; `a silent source has a peak of %d`; `every peak is 0`; `the source does not measure: %s`; `audio.mp4 does not measure: %s`; `audio.mp4's true peak is %.1f dBTP, over %.1f`; `audio.mp4 is %.1f LUFS, louder than %.0f LUFS`; `audio.mp4's loudness range is %.1f LU, the source's %.1f`; `a log line carries the source's metadata`; `%s carries the source's metadata` (approved, Luna pass 5; plan 3 Task 7). Each `%s` after a colon is a job code, a system error number's text or one of the meter's fixed reasons |
| `engine.selftest.reason.tls` | `tls-roots`'s reasons: `no root trusted by this binary can verify S3's certificate`; `S3's certificate does not verify`; `the embedded S3 chain does not parse` (approved, Luna pass 5; branch review round 1) |
| `engine.selftest.measured` | `%s: source %.1f LUFS, %.1f dBTP, LRA %.1f LU; audio.mp4 %.1f LUFS, %.1f dBTP, LRA %.1f LU` (approved, Luna pass 5; plan 3 Task 7). On stderr, the voice case only |
| `engine.loudness.reason.lra` | `the ebur128 summary's LRA is not a number`, `the ebur128 summary has no LRA` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.usage` | `usage: carlos-media drill <creds\|dns\|net <address>…\|endpoints\|endpoints-verdict <A> <B> <C>\|hostile-timer\|fill-scratch\|many-files\|bad-outputs>` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.creds` | `PASS creds env: no credential variable; AWS variables set: %s` (names, or `none`); `FAIL creds env: %s is set` (a variable's name); `PASS creds 169.254.170.2: unreachable`, `PASS creds 169.254.170.2: answered with no credential`, `FAIL creds 169.254.170.2: answered with a credential`; `PASS creds 169.254.169.254: unreachable`, `FAIL creds 169.254.169.254: reachable`; `PASS creds task metadata: %s is not set`, `PASS creds task metadata: no answer holds a credential`, `FAIL creds task metadata: an answer holds a credential` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.dns` | `PASS dns %s: resolves`, `FAIL dns %s: does not resolve` (an allowed name); `PASS dns %s: does not resolve`, `FAIL dns %s: resolves` (a blocked one); `FAIL dns: no region in AWS_REGION or AWS_DEFAULT_REGION` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.net` | `PASS net %s: no connection`, `FAIL net %s: connected` (an address and port); `FAIL net: an argument is not an IP address with an optional port` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.endpoints` | `%s ok`, `%s refused %s` (an endpoint: `s3`, `ecr-api`, `ecr-docker`, `logs`; a status code or `conn`), the only stdout of a pass; `drill endpoints: CARLOS_MEDIA_DRILL does not hold the drill's input` on stderr (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.verdict` | the table head `endpoint     A (saved)      B (open)       C (restored)`, then one row per endpoint of cells (`ok`, `refused %s`, `missing`, `malformed`); `FAIL %s phase %s: %s, want %s` (an endpoint, A/B/C, a cell, `refused` or `ok`); `PASS endpoints: refused under the saved and restored policies, ok under the open one, at all four endpoints` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.hostile_timer` | `FAIL hostile-timer: not PID 1 of its own PID namespace; refusing to signal every process`; `hostile-timer: ignoring SIGTERM and SIGINT; sent SIGKILL to %d other processes and to -1; repeating until the deadline ends the task` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.child_job` | `PASS %s: the job failed %s in %s; %s; no child left; outputs reset` (the evidence: `the child met %s and the scratch read full`, ENOSPC or EDQUOT, or `%d files were made`); `FAIL %s: %s (job %s, in %s)`, the reason one of `the child never met a full file system`, `the scratch did not read full`, `the job did not end %s`, `the child made %d files, not 100000`, `a child outlived the cleanup`, `the outputs were not reset: %s`, `the scratch is unusable: %s`; `FAIL %s: the binary's own path is unknown` (`fill-scratch` or `many-files`; a job code or `no error`; a duration) (approved, Luna pass 5; plan 3 Task 7, fix 1) |
| `engine.harden.failed` | `carlos-media: cannot make the process non-dumpable: %s` (approved, Luna pass 5; plan 3 Task 7 fix 1). The system's error; codec, selftest and the drills then exit 1 having read nothing |
| `engine.drill.bad_outputs` | `PASS bad-outputs %s %s: refused (%s)` (an output's name, a kind: `symlink`, `hardlink`, `fifo`, `directory`, `empty`, `oversize`; `engine.collect.refused`'s text), `FAIL bad-outputs %s %s: not refused`, `FAIL bad-outputs: the drill could not run: %s`, `FAIL bad-outputs: %d PUTs attempted, want 0`, `PASS bad-outputs: 0 PUTs attempted` (approved, Luna pass 5; plan 3 Task 7) |
| `engine.drill.unsupported` | `FAIL %s: unsupported on this system` (approved, Luna pass 5; plan 3 Task 7). Off Linux only |
| `engine.drill.child` | `hostile child: exhausted: ENOSPC` or `EDQUOT` (on the child's stdout: the drill's evidence, fix 1), `hostile child: unknown kind`, `hostile child: no file system status: %s`, `hostile child: refusing to fill a %d-byte file system`, `hostile child: %s` (on the hostile child's stderr; it reaches the task's log only as `engine.encode.failed`'s tail) (approved, Luna pass 5; plan 3 Task 7) |
| `script.endpoint_drill.usage` | `usage: media-endpoint-drill.sh run --profile <p> --foreign-profile <p> --cluster <arn> --task-definition <arn> --repository <name> --bucket <name> --subnets <id,...> --security-group <id> --engine-root <dir> \| restore <run dir>` (approved, Luna pass 5; plan 3 Task 7 fix 2) |
| `script.endpoint_drill.progress` | `media-endpoint-drill: run directory %s`; `media-endpoint-drill: applying the fixture`; `media-endpoint-drill: phase A: the endpoints' real policies`; `media-endpoint-drill: phase B: the endpoints opened to full access`; `media-endpoint-drill: phase C: the endpoints' real policies again`; `media-endpoint-drill: phase A was not refused at every endpoint; the endpoints are not opened`; `media-endpoint-drill: kept %s; finish with: %s restore %s` (approved, Luna pass 5; plan 3 Task 7 fix 2). On stderr |
| `script.endpoint_drill.restore` | `cleaned %s`, `NOT CLEANED %s` (an item: `engine-policies`, `fixture`, `input`) (approved, Luna pass 5; plan 3 Task 7 fix 2). On stdout |
| `script.endpoint_drill.refused` | `media-endpoint-drill: refusing to run with xtrace on: it would print the drill's secrets`; `media-endpoint-drill: refusing to run with BASH_XTRACEFD set: it would print the drill's secrets`; `media-endpoint-drill: %s/drill.conf is damaged; nothing was changed. Restore the engine root and destroy the fixture by hand.`; `media-endpoint-drill: the engine root's normal media_engine_drill input is not null: its next ordinary apply would reopen the drill`; `media-endpoint-drill: the fixture's first apply did not finish, so a resource may exist that tofu never saved.`; `media-endpoint-drill: look for the user carlos-media-drill-%s and the log group carlos-media-endpoint-drill-%s in the foreign account, and the bucket %s in dev`; `media-endpoint-drill: delete what you find, then remove %s` (approved, Luna pass 5; plan 3 Task 7 fixes 2 and 3). On stderr |
| `script.endpoint_drill.error` | `media-endpoint-drill: ` then one of: `--engine-root is not a directory`; `--engine-root has characters the drill cannot record`; `--cluster is not a cluster ARN`; `the dev profile does not answer`; `the dev profile is not the cluster's account`; `the foreign profile does not answer`; `the foreign profile has no account`; `the foreign profile is the dev account: the drill needs an unrelated account`; `the task definition cannot be read`; `the codec image is not pinned by digest`; `the codec image is not from --repository`; `the codec container has no awslogs group and prefix`; `no run directory`; `no run id`; `the run directory cannot be written`; `the engine root declares no media_engine_drill variable`; `the engine root does not initialise`; `TF_VAR_media_engine_drill is set; unset it first`; `the engine root's normal media_engine_drill input is not null; set it back first`; `the engine root's policies have changes pending; apply or revert them first`; `the engine root's variables cannot be written`; `the engine root was not applied`; `the fixture cannot be copied`; `the fixture's variables cannot be written`; `the fixture does not initialise`; `the fixture was not applied`; `the fixture has no user`; `the fixture's user is not the expected one`; `the user's key was not created`; `the GET was not presigned`; `the registry token was not minted`; `the log stream was not created`; `a minted value cannot be written as JSON`; `the drill's input cannot be written`; `a drill task did not start`; `the drill task did not stop in time`; `the drill task's output is incomplete` (approved, Luna pass 5; plan 3 Task 7 fix 2). On stderr |

### AWS adapter diagnostics: `internal/mediaaws` (plan 3 Task 9)

Operator-facing text: these errors reach the console's log and `carlos system
media status` verbatim. Every line is fixed words, an AWS operation, an API
code or an HTTP status. None ever holds a URL, a query, a header, a credential
or a session policy. `CARLOS_MEDIA_ENGINE` refusals at startup are diagnostics
for whoever deploys the console and are not listed here.

| Key | Text |
|---|---|
| `engine.aws.error` | `media: %s: %s`, an operation (`ecs RunTask`, `ecs DescribeTasks`, `ecs ListTasks`, `ecs StopTask`, `ecs DescribeTaskDefinition`, `sts AssumeRole`, `assume the conversion role`, `presign a transfer`, `grant`, `store bucket`, `bucket settings`, `load AWS configuration`, or `s3 ` and the S3 call) and one of the `engine.aws.cause.*` or `engine.aws.grant.*` texts (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.canceled` | `canceled` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.timeout` | `timed out` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.api` | `%s (HTTP %d)` or `%s` (an AWS error code), or `HTTP %d` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.transport` | `the request failed before an answer came back` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.task_unreadable` | `a task could not be read: %s`, `%s` one of the `engine.aws.failure.*` words, never the reason ECS gave (approved, Luna pass 5; plan 3 Task 9, branch review round 1) |
| `engine.aws.failure.known` | The words shown for a failure reason ECS gave that this console recognises: `MISSING`, `RESOURCE:CPU`, `RESOURCE:MEMORY`, `RESOURCE:PORTS`, `RESOURCE:PORTS_TCP`, `RESOURCE:PORTS_UDP`, `RESOURCE:ENI`, `RESOURCE:GPU`, `RESOURCE (a resource this console does not name)`, `Capacity is unavailable`, `AGENT`, `ATTRIBUTE`, `LOCATION` (approved, Luna pass 5; branch review round 1) |
| `engine.aws.failure.unrepeated` | `the engine gave a reason this console does not repeat`, for any other reason; `no reason reported` for an empty one (approved, Luna pass 5; branch review round 1) |
| `engine.aws.cause.other_revision` | `the answer is not about the revision asked for` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.no_etag` | `the answer holds no ETag` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.listed_key` | `a listed key is not URL encoded` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.outside_derived` | `refused a key outside derived/` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.canonical_rule` | `the canonical rule cannot be read` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.no_credentials` | `media: sts AssumeRole: the answer holds no complete credentials` (approved, Luna pass 5; plan 3 Task 9). Not logged as written today: the grant replaces any error that is not the adapter's own, so this case reaches the log as `media: assume the conversion role: the request failed before an answer came back` (a follow-up in `media-conversion-followups.md`) |
| `engine.aws.cause.no_expiry` | `the session has no expiry` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.policy` | `the session policy cannot be built` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.cause.store_bucket` | `the bucket is not a bucket name`, `the bucket is outside this deployment's store prefix` (approved, Luna pass 5; plan 3 Task 9 fix 1) |
| `engine.aws.cause.no_account` | `no account to expect as the bucket's owner` (approved, Luna pass 5; plan 3 Task 9 fix 1) |
| `engine.aws.grant.request` | `the execution is not 32 hex characters`, `the source key is not valid`, `the source ETag is not valid`, `the output prefix is not a directory under derived/`, `the grant does not name %d outputs`, `an output's name or content type is not one the engine writes` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.grant.presign` | `the presigned transfers do not share one credential`, `an output's URL is not under the output prefix`, `a presigned URL does not have the expected shape`, `a presigned URL does not sign the expected headers` (approved, Luna pass 5; plan 3 Task 9) |
| `engine.aws.rejected` | `engine rejected the launch: %s`; `engine rejected the launch (retryable): %s`. The reason: an AWS error code, `HTTP 429`, one of the `engine.aws.failure.*` words, `no task definition for this class`, `no task and no failure reported`, or `the API refused the request` (approved, Luna pass 5; plan 3 Task 9, branch review round 1) |
| `console.media.off_at_boot` | `console: media conversion is off until the cloud answers; trying again in the background: %v`, logged once at boot when the cloud account cannot be read or a client cannot be built (changed in branch review round 1: the console retries the wiring instead of waiting for the next start). `%v` is `the cloud account could not be reached: <step>: <cause>`. The step is `sts GetCallerIdentity`, `build the S3 client` or `build the conversion engine`; the cause is one of the `engine.aws.cause.*` texts, never the error's own message (approved, Luna pass 5; plan 3 Task 10 fix 2) |
| `console.media.on_after_retry` | `console: media conversion is on: the cloud answered`, logged once when the background retry wires media after `console.media.off_at_boot` (approved, Luna pass 5; branch review round 1) |
| `console.media.retry_refused` | `console: media conversion stays off: %v`, logged once when the background retry finds a setting that is wrong (the engine's account is not the console's, or its limits are refused); `%v` is the refusal the boot would have stopped on: it names the setting, and an account mismatch quotes both account IDs; never a credential (approved, Luna pass 5; branch review round 1) |
| `console.media.launch_cancelled` | `media jobs: launch %s: grant: %v; the launch was cancelled, back to queued`, `media jobs: launch %s: %v before RunTask; the launch was cancelled, back to queued`, logged when the console stops during a launch (spec A5): the row goes back to `queued`, uncharged, without using its one retry. `%s` is the job (account/app/id); `%v` is the grant's `engine.aws.error` text in the first, Go's context error in the second (approved, Luna pass 5; A5) |

### The media-engine module (plan 3 Task 11)

The module's README and its plan-time refusals, for whoever deploys it. The
reaper's lines reach only the task's stop reason and the function's own log.

| Key | Text |
|---|---|
| `infra.media_engine.readme` | The whole of `infra/modules/media-engine/README.md` (approved, Luna pass 5; plan 3 Task 11) |
| `infra.modules_readme.media_engine` | The `media-engine` section of `infra/modules/README.md` (approved, Luna pass 5; plan 3 Task 11) |
| `infra.media_engine.readme.rollout` | The `Change the image` and `Roll back` sections of `infra/modules/media-engine/README.md`, and the sentence on deregistering revisions under `Removing the module` (approved, Luna pass 5; plan 3 Task 11 fix 1) |
| `infra.media_engine.readme.transfers_gate` | The last activation check in `infra/modules/media-engine/README.md`, on transfers resolving and the ECR image pull (approved, Luna pass 5; plan 3 Task 11 fix 1) |
| `infra.media_engine.descriptions` | Every variable and output `description` in `infra/modules/media-engine/variables.tf` and `outputs.tf` (approved, Luna pass 5; plan 3 Task 11) |
| `infra.media_engine.refused.variables` | Every `error_message` in `infra/modules/media-engine/variables.tf` (approved, Luna pass 5; plan 3 Task 11) |
| `infra.media_engine.refused.region` | `The media engine must run in the store region: region and store_region differ.` (approved, Luna pass 5; plan 3 Task 11) |
| `infra.media_engine.refused.drill_account` | `The drill's foreign principal must be in another account.` (approved, Luna pass 5; plan 3 Task 11) |
| `engine.reaper.stop_reason` | `carlos media reaper: older than %d minutes`, the stop reason ECS records. `%d` is `MAX_AGE_MINUTES` (approved, Luna pass 5; plan 3 Task 11) |
| `engine.reaper.undescribed` | `carlos media reaper: a task could not be described` (approved, Luna pass 5; plan 3 Task 11) |
| `engine.reaper.not_stopped` | `carlos media reaper: %d of %d tasks were not stopped` (approved, Luna pass 5; plan 3 Task 11) |

### The region-host store_conversion switch (plan 3 Task 12)

The module's README section, its variable description and its plan-time
refusal, for whoever deploys it.

| Key | Text |
|---|---|
| `infra.region_host.readme.store_conversion` | The `Media conversion and browser uploads` section of `infra/modules/region-host/README.md`, including the prefix rule and the customer-managed policy paragraphs (approved, Luna pass 5; plan 3 Task 12, fix 1) |
| `infra.region_host.store_conversion.description` | The `description` of `variable "store_conversion"` in `infra/modules/region-host/variables.tf` (approved, Luna pass 5; plan 3 Task 12) |
| `infra.region_host.store_conversion.refused` | `store_conversion needs store_bucket_prefix: with no prefix there are no object stores on this deployment to convert, and the grant would name every bucket in the account.` (approved, Luna pass 5; plan 3 Task 12) |
| `infra.region_host.store_conversion.refused_prefix` | `store_conversion needs a dedicated store_bucket_prefix: lower-case letters, digits and hyphens, ending in -store-, such as carlos-store-. A broader prefix such as carlos- can match the platform's own buckets, and this grant can replace the CORS, lifecycle and tag settings of every bucket it matches.` (approved, Luna pass 5; plan 3 Task 12 fix 1) |
| `infra.region_host.store_conversion.refused_overlap` | `store_conversion refuses a store_bucket_prefix that matches the deployment, data or sibling staging buckets, because this grant can replace the CORS, lifecycle and tag settings of every bucket it matches. Choose a prefix none of those bucket names start with.` (approved, Luna pass 5; plan 3 Task 12 fix 1) |
| `infra.region_host.store_conversion.refused_fleet_overlap` | `store_conversion refuses a store_bucket_prefix that overlaps managed_fleet_bucket_prefix, even with managed fleets off, because fleet buckets outlive the switch and this grant can replace the CORS, lifecycle and tag settings of every bucket it matches. Choose prefixes where neither starts with the other.` (approved, Luna pass 5; plan 3 Task 12 fix 2) |
| `infra.region_host.store_conversion.refused_inline_fleets` | `store_conversion with managed fleets on needs managed_fleets_inline_retired = true, so the inline copy of the managed fleet grant stops taking up the console role's limited inline policy space. Apply once with it false to attach the managed copy, then set it true and apply again.` (approved, Luna pass 5; plan 3 Task 12 fix 2) |
| `infra.region_host.managed_fleets.refused_size` | `The managed fleet grant has too many regions for a customer-managed policy (6,144 characters), so its inline copy cannot be retired yet. Set managed_fleets_inline_retired back to false, or name fewer managed fleet regions, subnets or security groups.` (approved, Luna pass 5; plan 3 Task 12 fix 3) |
| `infra.region_host.managed_fleets.refused_inline_total` | Once the inline copy is retired: `This host role's inline policies exceed IAM's 10,240-character total. Turn off a grant this host does not need.` Before: `With the managed fleet grant this host role's inline policies exceed IAM's 10,240-character total. Name fewer managed fleet regions, subnets or security groups, turn off a grant this host does not need, or retire the inline copy (managed_fleets_inline_retired).` (approved, Luna pass 5; plan 3 Task 12 fix 3) |
| `infra.region_host.managed_fleets_inline_retired.description` | The `description` of `variable "managed_fleets_inline_retired"` in `infra/modules/region-host/variables.tf` (approved, Luna pass 5; plan 3 Task 12 fix 2) |
| `infra.region_host.readme.managed_fleets_move` | The `Moving the managed fleet grant` section of `infra/modules/region-host/README.md`, and the fleet prefix sentences in `Media conversion and browser uploads` (approved, Luna pass 5; plan 3 Task 12 fix 2) |
| `infra.media_engine.readme.console_policy` | The paragraph on the customer-managed console policy in `infra/modules/media-engine/README.md`, before `Region` (approved, Luna pass 5; plan 3 Task 12 fix 1) |
