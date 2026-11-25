# Media conversion, plan 2 (the console side) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every app with a provisioned store and a Service credential can ask the console to convert a video or audio object, poll the job, and get its output keys, with the one-row lifecycle, store provenance, the allowance and the uploads verb all built and tested against fakes.
**Architecture:** `internal/media` is a stdlib-only leaf holding every shared name: presets, classes, limits, the job id, the codec's payload and result schema, exit codes, error codes and the `Engine` and `Grants` interfaces (with fakes in `internal/media/mediatest`). `internal/mediajobs` owns the `media_jobs` table and every transition as one SQL transaction, driven by a single-goroutine pass; `internal/sim/mediajobs` runs it under randomized interleavings and checks I1 to I8. The console adds the door, the store-provenance check (`internal/storecfg`), retirement at every store teardown, the `media_minutes_month` cap, `carlos store uploads`, the CLI verbs and the docs; AWS adapters arrive in plan 3.
**Tech Stack:** Go 1.26, `database/sql` over `modernc.org/sqlite` (the console store), `net/http`, the console's existing gates (`apiAccountApp`, `storeWalks`, plan caps), `clireg`.
**Spec:** docs/superpowers/specs/2026-11-16-video-conversion-design.md (rev 8, approved)
**Status:** reviewed, round 3 closed (no P1)

## Global Constraints

- Door paths: `POST /api/cli/apps/{account}/{app}/media/conversions` and `GET /api/cli/apps/{account}/{app}/media/conversions/{id}`, both `svcrole.Allow(svcrole.Service)`, both resolved through `apiAccountApp`. `s.allowWrite` does not apply.
- POST body is strict JSON, at most 4 KiB: `key` (required), `preset` (`video-720p` default, or `audio-aac`), `class` (`short` or `long`; absent: the source's size picks).
- Job id: the first 32 hex characters of SHA-256 over `"v1"`, key, ETag (no quotes), preset and class, each followed by one zero byte.
- Execution id: 32 hex characters from 16 bytes of `crypto/rand`. It is RunTask's `startedBy` and its idempotency token.
- Output keys: `derived/<key>/<etag>/<preset>/<execution>/` + `video.mp4`, `video.m3u8`, `poster.jpg` (video) or `audio.mp4`, `audio.m3u8`, `peaks.json` (audio). Result object: `media-results/<execution>.json` in the deployment bucket, read bounded to 64 KiB.
- Classes (§7.1): video short (picked up to 1 GiB): 4 vCPU, 8 GB, deadline 15 min, granted 10 min; video long: 16 vCPU, 32 GB, 50 min, the video maximum; audio short (up to 256 MiB): 1 vCPU, 2 GB, 10 min, 2 h; audio long: 2 vCPU, 4 GB, 50 min, the audio maximum. Ephemeral storage 20 GiB, or source size plus 8 GiB when more.
- Maximums (settings, `CARLOS_MEDIA_LIMITS`; plan 1's values, spec §11 A7, and A9's three hours): video 3 h for SDR up to 1080p (A9; 2 h before it), 75 min for HDR up to 1080p (`video_max_hdr`), 30 min above 1080p, 40 GiB; audio 8 h, 10 GiB; 3840x2160, 60 fps. The short video class takes nothing above 1080p (A7).
- Fair use: 6 short and 2 long tasks in the deployment, 2 short and 1 long per account, counted as rows with a dispatched execution and `task_stopped` false; per account 20 queued or running (429) and 30 submissions a minute with a burst of 10 (429); deployment-wide 200 queued (503).
- Stop grace 30 s. Full bound = `deadline_s` + 30 s. Grant lifetime 1 h. Deadline at most 50 min. Under 3 min of deadline: wait while the account has another execution running, else fail `allowance_exceeded` uncharged.
- Weights: `video-720p` 1, video above 1080p 2 (spec §11 A7, Paul's option A), `audio-aac` 0.1, held as tenths (10, 20 and 1) so every allowance figure is an integer: units = milliseconds × weight-tenths. A settled row is charged at the weight its probe measured (`weight_tenths`); a running long video row is reserved at 2.
- Allowance: `media_minutes_month`, monthly, warning at the limit, 402 from `capMessage` at twice the limit, ops accounts exempt, 0 = no limit, `capID` `media`. No catalog: `account_minutes` from `CARLOS_MEDIA_LIMITS`.
- One SQLite connection (`internal/console/store.go:122`): every query inside a transaction goes through its `*sql.Tx`, and no network call (engine, grants, storecfg) is ever made inside a transaction.
- Lock order: the store walk lock (`storeWalks.lock(acct, app, "")`) before any transaction, never the reverse. `mediajobs.Retire` never takes the lock; its caller holds it.
- Charging a `done` job (spec §7.3 and §11 A2): `w × source_ms`. A reported duration below 0 or above `granted_s·1000` is invalid output (`engine_failed`, charged ECS's runtime), so a done charge never exceeds the reservation. A2 states the residual risk: a tenant who compromises the codec in their own job can under-report within that range. Failed rows are charged `w × charged_ms` as the spec says; `charged_ms` is always ECS's runtime (I3).
- Host-claim consoles (`CARLOS_HOST_CLAIM`, still read on `main` at `cmd/console/main.go:2042`): media conversion and browser uploads are refused there with their own copy (`media.claims_console`, 503 `claims_console`), `media_jobs` is gated with `Refuse`, and plan 3's boot wiring refuses `CARLOS_MEDIA_ENGINE` with `CARLOS_HOST_CLAIM`. This is the exception spec §11 A1 authorises, until the claims cleanup removes that mode.
- Error bodies: `jsonErrorCode(w, status, code, msg)` (`{"error": msg, "code": code}`). Job errors in a job answer are `{"code", "message"}`, the message always from the copy deck by code, never from the result object.
- Every user-facing string comes from the approved copy deck (Task 0). Copy voice: no em dashes; CLI and JSON errors lower case with no trailing full stop; neutral examples (`shop`, `shop.example.com`).
- Local tests: targeted `go test ./internal/<pkg>/... -run 'TestX' -count=1` only. Never set `GOCACHE`. CGO stays off (`CGO_ENABLED=0` builds).
- The root `carlos` package never imports `internal/media`, `internal/mediajobs` or `internal/storecfg` (it decodes answers into local structs), so none of them enters the root census scope.
- Branch: `media-conversion`, cut from amadan `main` after the design branch merges. Plans 2 and 3 are one branch, one whole-branch review and one merge. Do not push between Task 1 and Task 2 (Task 1 leaves the simulation red).
- Review budget: AGENTS.md stopping rules. Tasks marked **[Astra]** get their own review before the next task starts; everything else is covered by the whole-branch review.

## Review Focus

1. **Phone file names.** `uploads/IMG 0001 (1).MOV`, `uploads/vidéo.mov` (NFC and NFD), `a+b%20c.mov`, and `x/../derived/y.mov`: the first four convert with the exact key echoed back and correctly escaped transfers; the dot segment is `bad_key`. Test: Task 5 `TestDoorKeysPeopleActuallyUpload`, and Task 1 `TestTransfersURLEscapesKeys`.
2. **Multipart ETags.** A source uploaded in parts has an ETag like `"9b2cf535f27731c974343645a3985328-12"`; the job id, the output prefix and the signed `If-Match` all use it unquoted and unchanged. Test: Task 1 `TestJobIDAndPrefixWithMultipartETag`.
3. **An app that polls with POST.** Fifty repeat POSTs of the same key in a minute answer 200 with the same job, start nothing, charge nothing and never 429. Test: Task 5 `TestRepeatPostIsNotRateLimited`.
4. **A job that ends after midnight on the last day of the month.** It is charged in the month it ended; its reservation counted in both months while it ran. Test: Task 2 `TestChargeLandsInTheMonthItEnded`.
5. **The account goes write-denied after submitting.** A queued row fails `store_writes_denied` uncharged at dispatch; a running row finishes and commits. Test: Task 2 `TestWritesDeniedBetweenSubmitAndDispatch`.

---

### Task 0: Copy deck and UX pass

**Files:**
- Create: `docs/superpowers/notes/media-conversion-copy-deck.md`
- Create: `docs/superpowers/notes/media-conversion-usage-mockup.html` (the kit, `docs/console-mockup-kit/shell.html`)

The deck holds every string Tasks 3 to 11 write. Drafts below; implementers copy from the approved deck, never from this plan. `%s`/`%d` are filled by code.

| Key | Draft |
|---|---|
| `media.not_configured` (503) | `media conversion is not set up on this deployment` |
| `media.claims_console` (503) | `media conversion and browser uploads are not available on this console while it runs in host-claim mode` |
| `media.engine_misconfigured` (503) | `the conversion engine failed its safety checks, so no conversion starts. ask this deployment's operator` |
| `media.bad_key` (400) | `name the source object, e.g. {"key": "uploads/a1b2.mov"}. a key is at most 512 bytes, has no control characters and no "." or ".." segment, and is not under derived/` |
| `media.unknown_preset` (400) | `preset is video-720p or audio-aac` |
| `media.unknown_class` (400) | `class is short or long` |
| `media.no_store` (409) | `%s has no object store yet. create one with carlos store create --app %s` |
| `media.store_unverified` (409) | `this store cannot be used for conversion: %s. fix that and submit again` |
| `media.check.name` / `.owner` / `.region` / `.encryption` / `.versioning` / `.policy` / `.lifecycle` / `.cors` | `its bucket is not named the way this deployment names buckets` / `its bucket belongs to another AWS account` / `its bucket is in another region` / `its bucket uses SSE-KMS, and conversion needs SSE-S3` / `its bucket has versioning turned on` / `its bucket has a bucket policy this platform did not write` / `its bucket has a lifecycle rule this platform did not write` / `its bucket has a CORS rule this platform did not write` |
| `media.no_engine_in_region` (409) | `conversion runs in %s, and this store is in %s` |
| `media.store_writes_denied` (402) | `this store refuses new objects because the account is past its storage allowance, so conversion cannot write its outputs` |
| `media.source_not_found` (404) | `there is no object at that key` |
| `media.source_unreadable` (409) | `that object cannot be read for conversion. it may have been found infected` |
| `media.source_too_large` (413) | `that object is %s. %s converts sources up to %s` |
| `cli.cap.media_minutes` (402) | `this account has used %d media minutes this month, twice its monthly limit of %d. conversion starts again on the 1st of the UTC month, or move to a larger plan` |
| `media.busy_account` (429) | `this account already has %d conversions waiting or running. wait for one to finish` |
| `media.rate` (429) | `this account has asked for more than %d conversions in a minute. try again in a moment` |
| `media.queue_full` (503) | `the conversion queue is full. try again in a minute` |
| `media.job_not_found` (404) | `this app has no conversion with that id` |
| `media.job.unsupported_container` | `the file is not a format conversion reads. video: MP4, MOV, 3GP, WebM or MKV; audio also MP3, WAV, FLAC or Ogg` |
| `media.job.no_video` / `no_audio` | `the file has no video track. convert it with "preset": "audio-aac"` / `the file has no audio track` |
| `media.job.unsupported_video_codec` / `unsupported_audio_codec` | `the video codec is not one conversion reads: H.264, HEVC, VP8, VP9 or AV1` / `the audio codec is not one conversion reads: AAC, Opus, Vorbis, MP3, FLAC or PCM` |
| `media.job.source_dimensions` / `source_frame_rate` | `the video is larger than 3840x2160` / `the video is over 60 frames a second` |
| `media.job.source_too_long` | `the file is longer than %s, the most this preset converts` |
| `media.job.needs_long_class` | `the file is longer than %s, the most the short class converts. submit it again with "class": "long"` |
| `media.job.allowance_exceeded` | `this account's media allowance for the month does not cover this file` |
| `media.job.unreadable` | `the file could not be read. it may be damaged or cut short` |
| `media.job.output_too_large` | `a converted file would be over 5 GB, the most one output can be` |
| `media.job.unsupported_hdr` | `this kind of HDR video cannot be converted yet` |
| `media.job.source_changed` / `source_unreadable` / `source_not_found` / `source_too_large` | `the object changed after it was submitted. submit it again` / door copy / door copy / door copy |
| `media.job.grant_expired` / `deadline_exceeded` | `the conversion ran past its one-hour window` / `the conversion took longer than its time limit and was stopped` |
| `media.job.engine_failed` / `engine_unavailable` / `engine_lost` | `the conversion engine failed on this file` / `the conversion engine could not start. upload the file again to try once more` / `the conversion engine lost track of this job. upload the file again to try once more` |
| `media.job.store_changed` / `store_writes_denied` | `the store was replaced while this job waited` / door copy |
| `media.retire_pending` (browser flash) | `Conversions for “%s” are still stopping. Try again in a minute.` |
| `uploads.*` (CLI/JSON) | `uploads.not_configured` (503) `browser uploads are not set up on this deployment`; `uploads.bad_origin` (400) `%q is not an origin uploads accept. use https:// and a host, or http://localhost:<port>`; `uploads.too_many_origins` (400) `at most 8 origins`; `uploads.no_hosts` (409) `this app has no ready platform hostname yet. name the origins with --origin` |
| CLI lines | `media convert`: `id       %s` / `state    %s` / `error    %s (%s)` / `output   %s  %s  %s`; `system media status`: `engine   configured in %s` / `engine   not configured` / `image    %s, built %s, ffmpeg %s` / `warning  the image is %d days old. rebuild it and roll it out` / `gate     %s ok` / `gate     %s refused: %s` / `queue    %d short, %d long` / `running  %d short, %d long` / `24 hours %d done, %d failed` ; `store uploads status`: `uploads  on` / `uploads  off` / `origins  %s` / `bucket   matches` / `bucket   changed: %s` |
| Usage | `usage.label.media` `Media minutes`; `limit.media` `%s media minutes a month`; `usage.media` `%d of %d media minutes this month`; `banner.media_refused` `This account has used twice its media allowance this month. New conversions are refused until the 1st of the UTC month, or until it moves to a larger plan.`; `cli.media_refused`, `cli.media_over`, `banner.media_over` as their PDF siblings with "media allowance" and "conversions" |

- [ ] **Step 1: UX pass.** In the kit, mock the billing page's usage list with the new "Media minutes" row beside "PDFs" (warn and over states), at 390 px and desktop, light and dark. Write each CLI output above as an 80-column sample in the deck (`media convert --wait` done and failed, `system media status` healthy and with a stale image and a refused gate, `store uploads status` on, off and changed). Fix what reads badly before review.
- [ ] **Step 2:** Write the deck file with the table above, the samples and the mockup link.
- [ ] **Step 3:** Run the copy-review skill on it. Wait for Paul's edits. Apply them verbatim.
- [ ] **Step 4:** Commit: `docs: media conversion copy deck, approved`.

---

### Task 1: Shared types, the job API, and the simulation (red)

**Files:**
- Create: `internal/media/media.go`, `internal/media/limits.go`, `internal/media/payload.go`, `internal/media/result.go`, `internal/media/engine.go`, `internal/media/media_test.go`, `internal/media/payload_test.go`
- Create: `internal/media/mediatest/engine.go`, `internal/media/mediatest/grants.go`
- Create: `internal/mediajobs/jobs.go` (declarations; every method body `return …, errNotImplemented`), `internal/mediajobs/schema.go`
- Create: `internal/sim/mediajobs/sim_test.go`, `world_test.go`, `actions_test.go`, `invariants_test.go`, `witness_test.go`

**Interfaces:**
- Produces in `internal/media` (stdlib only):
  - `const PresetVideo720p = "video-720p"`, `PresetAudioAAC = "audio-aac"`, `ClassShort = "short"`, `ClassLong = "long"`.
  - `type ClassKey struct{ Preset, Class string }`, `func (k ClassKey) String() string` (`"video-720p/short"`).
  - `type ClassSpec struct{ Key ClassKey; PickUpTo int64; CPU, MemoryMiB int; Deadline, Granted time.Duration }` (`Granted` 0 = the preset maximum) and `func Class(k ClassKey) (ClassSpec, bool)` with the four rows of Global Constraints.
  - `func PickClass(preset, requested string, bytes int64) string`: `requested == "long"`, or bytes over the short row's `PickUpTo`, gives `long`; otherwise `short` (an explicit `short` above the threshold becomes `long`).
  - `func WeightTenths(preset string, above1080p bool) int64` (10, 20 above 1080p, audio 1), `func ReserveWeightTenths(k ClassKey) int64` and `func ChargeWeightTenths(k ClassKey, above1080p bool) int64` (spec §11 A7); `func OutputNames(preset string) []string`; `func ContentType(name string) string` (`video/mp4`, `application/vnd.apple.mpegurl`, `image/jpeg`, `audio/mp4`, `application/json`).
  - `func JobID(key, etag, preset, class string) string`; `func NewExecutionID() (string, error)`; `func OutputPrefix(key, etag, preset, execution string) string`; `func ResultKey(execution string) string`; `func ValidKey(key string) bool` (non-empty, at most 512 bytes, valid UTF-8, no byte below 0x20 or 0x7f, no `.` or `..` segment, not prefixed `derived/`).
  - `const (StopGrace = 30*time.Second; GrantLifetime = time.Hour; GrantMintSlack = 5*time.Minute; EngineRecordRetention = time.Hour; MinDeadline = 3*time.Minute; MaxDeadline = 50*time.Minute; PassEvery = 5*time.Second; FailedRetention = 90*24*time.Hour; MaxResultBytes = 64 << 10; MaxOverrideBytes = 8192; MaxPutBytes = 5 << 30; ScratchFloorGiB = 20; ScratchHeadroom = 8 << 30)`. `EngineRecordRetention` and `MaxOverrideBytes` are plan 1 measurements.
  - `func DeadlineSleep(start time.Time, deadline time.Duration, expiry time.Time) time.Duration`: the earlier of `start+deadline` and `expiry−StopGrace`, minus `start` (may be ≤ 0). Plan 3's deadline container and local runner both use it.
  - `func EphemeralGiB(sourceBytes int64) int`: 0 when `ceil((bytes+8 GiB)/GiB) <= 20`, else that figure (at most 200).
  - `type Limits struct{ VideoMax, VideoMaxHDR, VideoMaxHi, AudioMax time.Duration; VideoBytes, AudioBytes int64; AccountMinutes int64; Short, Long, AccountShort, AccountLong, AccountActive, PerMinute, Burst, Queue int }` and `func ParseLimits(v string) (Limits, error)`: comma-separated `key=value`; keys `video_max`, `video_max_hdr` (A7, default 75m), `video_max_hi`, `video_bytes`, `audio_max`, `audio_bytes`, `account_minutes`, `short`, `long`, `account_short`, `account_long`, `account_active`, `per_minute`, `burst`, `queue`; durations in Go syntax, bytes as an integer or `<n>GiB`/`<n>MiB`; `""` gives `3h,30m,40GiB,8h,10GiB,0,6,2,2,1,20,30,10,200` (`video_max` 3h since spec §11 A9); unknown, duplicate, negative or zero-count keys are errors; `account_minutes` may be 0.
  - `func (l Limits) MaxBytes(preset string) int64`, `func (l Limits) Granted(k ClassKey) time.Duration` (the class figure, or the preset maximum for long).
  - Error codes as `const Code… = "…"` for every code in the deck's `media.job.*` rows plus `CodeRetired = "retired"`; `var HandlerCodes map[string]bool` (the codes a result object may carry: every `media.job.*` code except `grant_expired`, `deadline_exceeded`, `engine_unavailable`, `engine_lost`, `retired`, `store_changed`, `store_writes_denied`).
  - Exit codes: `ExitDone = 0`, `ExitFailed = 1`, `ExitGrantExpired = 75`, `DeadlineExitReached = 0`, `DeadlineExitBadInput = 3`, `DeadlineExitStopped = 143`; container names `ContainerCodec = "codec"`, `ContainerDeadline = "deadline"`; env names `PayloadEnv = "CARLOS_MEDIA_JOB"`, `DeadlineEnv = "CARLOS_MEDIA_DEADLINE_S"`, `ExpiryEnv = "CARLOS_MEDIA_GRANT_EXPIRY"`.
  - `func ClassifyStop(resultErr string, codecExit, deadlineExit *int) string`: `resultErr` when it is in `HandlerCodes`; else `grant_expired` when codec exited 75; else `deadline_exceeded` when the deadline container exited `DeadlineExitReached`; else `engine_failed`.
  - Payload (`payload.go`), the codec's whole input, one env var:
    ```go
    const PayloadVersion = 1
    // A presigned URL is base + "?" + query. The query's parameters that are
    // identical in all five transfers (X-Amz-Algorithm, X-Amz-Credential,
    // X-Amz-Expires, X-Amz-Security-Token) are sent once as Shared; every other
    // parameter (X-Amz-Date, X-Amz-SignedHeaders, X-Amz-Signature, x-id, and any
    // the SDK adds) stays in the transfer's own Query. Both are kept exactly as
    // the SDK encoded them, never decoded and re-encoded.
    type Transfer struct {
        URL    string            `json:"u,omitempty"` // scheme://host/escaped-path, no query; empty for outputs
        Name   string            `json:"n,omitempty"` // output file name; its URL is Transfers.OutPrefix + Name
        Method string            `json:"m"`
        Query  string            `json:"q"`           // the raw query less the shared parameters
        Header map[string]string `json:"h,omitempty"` // the exact signed headers to send
    }
    type Transfers struct {
        Shared    string     `json:"s"` // the four shared parameters, raw, joined by "&"
        Source    Transfer   `json:"src"`
        OutPrefix string     `json:"op"`
        Outputs   []Transfer `json:"out"`
        Result    Transfer   `json:"res"`
    }
    func (t Transfers) URL(x Transfer) string // base + "?" + x.Query + "&" + t.Shared
    type JobLimits struct {
        SourceBytes int64  `json:"b"`
        GrantedMS   int64  `json:"g"`
        GrantedBy   string `json:"gb"` // "class" | "allowance"
        MaxMS       int64  `json:"d"`
        MaxHDRMS    int64  `json:"dr,omitempty"` // HDR video up to 1080p, spec §11 A7; 0 is MaxMS
        MaxHiMS     int64  `json:"dh"` // video sources above 1080p; 0 for audio
        OutputBytes int64  `json:"o"`
        Above1080pNeedsLong bool `json:"hl,omitempty"` // the short video class, spec §11 A7
    }
    type Payload struct {
        V         int       `json:"v"`
        Execution string    `json:"x"`
        Preset    string    `json:"p"`
        Limits    JobLimits `json:"l"`
        Expiry    int64     `json:"e"` // grant expiry, Unix seconds
        Transfers Transfers `json:"tr"`
    }
    func (p Payload) Validate() error // version, 32-hex execution, known preset, 3 outputs named OutputNames(preset), GET source, PUT outputs and result
    ```
  - Result (`result.go`):
    ```go
    const ResultVersion = 1
    type SourceFacts struct {
        DurationMS int64  `json:"duration_ms"`
        Width      int    `json:"width,omitempty"`
        Height     int    `json:"height,omitempty"`
        VideoCodec string `json:"video_codec,omitempty"`
        AudioCodec string `json:"audio_codec,omitempty"`
    }
    type OutputFact struct {
        Name        string `json:"name"`
        Bytes       int64  `json:"bytes"`
        ETag        string `json:"etag"` // "" when an upload retry met 412 (plan 3 Task 6); the console takes HEAD's
        ContentType string `json:"content_type"`
        Width       int    `json:"width,omitempty"`
        Height      int    `json:"height,omitempty"`
    }
    type Result struct {
        V         int          `json:"v"`
        Execution string       `json:"execution"`
        Error     string       `json:"error,omitempty"`
        Source    *SourceFacts `json:"source,omitempty"`
        FFmpeg    string       `json:"ffmpeg,omitempty"`
        Outputs   []OutputFact `json:"outputs,omitempty"`
    }
    func ParseResult(b []byte, execution, preset string) (Result, error) // strict decode; version 1; execution matches; Error in HandlerCodes or empty; when empty: Source set, exactly OutputNames(preset), sizes in 1..MaxPutBytes
    ```
  - Engine and grants (`engine.go`):
    ```go
    type RunRequest struct {
        Execution    string
        Class        ClassKey
        Payload      []byte // JSON of Payload
        DeadlineS    int64
        GrantExpiry  time.Time
        EphemeralGiB int
    }
    type Task struct {
        ARN, StartedBy, StopCode string
        Stopped                  bool
        StartedAt, StoppedAt     time.Time // zero when ECS has none
        CodecExit, DeadlineExit  *int
    }
    type Rejected struct{ Retryable bool; Reason string } // no task was created
    func (r *Rejected) Error() string
    type Misconfigured struct{ Revision, Check string }
    func (m *Misconfigured) Error() string
    type Engine interface {
        Run(ctx context.Context, req RunRequest) (arn string, err error) // *Rejected, or any other error = ambiguous
        Describe(ctx context.Context, arns []string) (found []Task, missing []string, err error)
        ListByStartedBy(ctx context.Context, execution string) (Task, bool, error) // RUNNING and STOPPED lists, described, matched on startedBy
        Stop(ctx context.Context, arn, reason string) error
        CheckRevision(ctx context.Context, class ClassKey) error // nil or *Misconfigured
    }
    var ErrNotFound, ErrDenied, ErrResultTooLarge error
    type ObjectHead struct{ Size int64; ETag string } // ETag unquoted
    type OutputFile struct{ Name, ContentType string }
    type GrantRequest struct {
        Bucket, SourceKey, SourceETag, OutputPrefix, Execution string
        Outputs []OutputFile
    }
    type Grants interface {
        Head(ctx context.Context, bucket, key string) (ObjectHead, error)          // conversion role; ErrNotFound, ErrDenied
        Grant(ctx context.Context, r GrantRequest) (Transfers, time.Time, error)   // conversion role; the expiry
        ReadResult(ctx context.Context, execution string) ([]byte, error)          // console role; ErrNotFound, ErrResultTooLarge
        DeleteResult(ctx context.Context, execution string) error                  // absent is success
        DeleteOutputs(ctx context.Context, bucket string, keys []string) error     // console role; absent is success
    }
    type ImageInfo struct {
        Digest  string `json:"digest"`
        BuiltAt string `json:"built_at"` // RFC 3339
        FFmpeg  string `json:"ffmpeg"`
    }
    ```
- Produces in `internal/media/mediatest`: `FakeEngine` and `FakeGrants` implementing the two interfaces, safe for concurrent use, with `Now func() time.Time`:
  - `FakeEngine.Script(outcomes ...RunOutcome)` queues the next `Run` answers: `RunOK`, `RunRejectedRetryable`, `RunRejectedFinal`, `RunAmbiguousCreated` (task created, error returned), `RunAmbiguousNotCreated`. Tasks stay `PENDING` until `Start(arn, at)`, then run until `Finish(arn, at, codecExit)`, `DeadlineFires(arn, at)` (deadline 0, codec 137) or `FailStart(arn, at)` (stopped, no start). `Expire(arn)` drops a stopped record. `Misconfigure(class, check)`. `Requests(execution) []media.RunRequest`.
  - `FakeGrants.Objects` (bucket/key → size, ETag, infected), `Results` (execution → bytes), `Granted` (output key → executions ever granted a PUT on it), `Deleted` (keys), `ResultTooLarge` (executions whose `ReadResult` answers `ErrResultTooLarge`). `Grant` returns transfers on `https://<bucket>.s3.test/` with expiry `Now()+GrantLifetime`; `Head` answers `ErrDenied` for an infected object.
- Produces in `internal/mediajobs` (declared here, bodies in Task 2): `var Schema []string`; `type StoreGuard interface{ Lock(account, app string) (unlock func()); Current(ctx context.Context, account, app string) (StoreFacts, error) }`; `type StoreFacts struct{ Exists bool; Incarnation, Bucket, Region string; WritesDenied bool }`; `type Deps struct{ Engine media.Engine; Grants media.Grants; Stores StoreGuard; Allowance func(ctx context.Context, account string) (minutes int64, err error); Limits media.Limits; Logf func(string, ...any) }`; `func New(db *sql.DB, d Deps) *Jobs`; `type SubmitRequest struct{ Account, App, Incarnation, Bucket, Key, ETag, Preset, Class string; Bytes int64; Now time.Time }`; `type Job struct{ Account, App, Incarnation, ID, Key, ETag, Preset, Class, Bucket, State, Execution, TaskARN, ErrorCode string; Bytes, GrantedS, DeadlineS, ChargedMS, SourceMS int64; StartFailures int; TaskStopped, Settled bool; Result *media.Result; SubmittedAt, DispatchedAt, CleanupDue, RetiredAt, EndedAt time.Time }`; `func (j *Jobs) Submit(ctx context.Context, r SubmitRequest) (Job, bool, error)`; `Lookup(ctx, account, app, incarnation, id string) (Job, bool, error)` (never a retired row); `Counts(ctx, account string) (accountActive, deploymentQueued int, err error)`; `ChargedMinutes(ctx, account string, monthStart time.Time) (int64, error)`; `type Usage struct{ Charged, Reserved int64 }` (units); `Usage(ctx, account string, monthStart time.Time) (Usage, error)`; `Pass(ctx, now)`, `Track(ctx, now)`, `Recover(ctx, now)`, `DispatchNext(ctx context.Context, class string, now time.Time) (*Launch, error)` (nil, nil when nothing is eligible), `Launch(ctx context.Context, l *Launch, now time.Time) error`, `Cleanup(ctx, now)`, `Prune(ctx, now)` (each `error`); `type Scope struct{ Account, App string }`; `Retire(ctx context.Context, s Scope, now time.Time) (pending int, err error)`; `type Summary struct{ Queued, Running map[string]int; Done24h, Failed24h int; FailedByCode map[string]int }`; `Summary(ctx, now time.Time) (Summary, error)`.

The simulation's steps, verbatim from spec §5.3: submit, dispatch, launch rejection, an ambiguous launch error, task start failure, task stop, a crash after launch with the task finishing before recovery, task record expiry, console restart, cleanup, app purge, store destroy and recreate, and two accounts' audio and video jobs dispatched and settled concurrently, including runs that end exactly at the deadline and inside the stop grace. Its invariants, verbatim:

- **I1. Discoverable.** Every job that is not terminal and settled is a `queued` or `running` row, and the pass finds work only by querying rows.
- **I2. Charged exactly once.** `settled` goes from false to true in the transaction that writes `charged_ms` and the terminal state, and nothing writes `charged_ms` afterwards.
- **I3. Never undercharged.** `charged_ms` is at least the time ECS reports the task ran, or the row's full bound when ECS cannot say.
- **I4. Obligations retained.** A row that is unsettled, has `cleanup_due` set, or has `task_stopped` false is never deleted.
- **I5. One execution.** A `done` row's outputs are the keys of its own `execution_id`, and no other execution ever held a request for them.
- **I6. Capacity.** The number of rows with a dispatched execution and `task_stopped` false never exceeds the dispatch cap, whatever their state or retirement.
- **I7. Store lifetime.** No row is admitted, dispatched or committed against a store incarnation other than its own, and a store is not destroyed while one of its rows has `task_stopped` false.
- **I8. Allowance** (§5.3's last sentence): no account is ever reserved or charged past its allowance: for every account with a limit, charged plus reserved this UTC month never exceeds twice the limit, in units, with a `done` row charged as Global Constraints say. The checker also requires every settled row's charge to be at least 0 and at most its reservation, and no execution to be dispatched on a revision `FakeEngine` marks misconfigured.

- [ ] **Step 1: Write the type tests** (`internal/media`):
  - `TestJobIDVector`: `JobID("uploads/a1b2.mov", "9b2cf535f27731c974343645a3985328", "video-720p", "short")` equals the hex of `sha256("v1\x00uploads/a1b2.mov\x009b2cf535f27731c974343645a3985328\x00video-720p\x00short\x00")[:16]` computed in the test, is 32 characters, and changes when only the class changes.
  - `TestJobIDAndPrefixWithMultipartETag` (Review Focus 2): ETag `"9b2cf535f27731c974343645a3985328-12"` with quotes is refused by the door's normaliser test helper; unquoted, `OutputPrefix("uploads/x.mov", "9b2c…-12", "video-720p", e)` is `derived/uploads/x.mov/9b2c…-12/video-720p/<e>/`.
  - `TestValidKey`: accepts `uploads/a1b2.mov`, `uploads/IMG 0001 (1).MOV`, `uploads/vidéo.mov`, `a+b%20c.mov`, a 512-byte key; refuses `""`, 513 bytes, `a\x00b`, `a\x7fb`, `derived/x`, `x/../y`, `./x`, `x/.`, invalid UTF-8.
  - `TestPickClass`: video 1<<30 short, 1<<30+1 long, explicit long at 1 byte long, explicit short at 2 GiB long; audio 256<<20 short, +1 long.
  - `TestParseLimits`: `""` gives the defaults; `video_max=1h,audio_bytes=5GiB` overrides two; `bogus=1`, `short=0`, `video_max=1h,video_max=2h`, `video_bytes=-1` are errors; `account_minutes=0` is fine.
  - `TestEphemeralGiB`: 0 bytes 0; 12 GiB 0 (20 exactly); 12 GiB+1 21; 40 GiB 48.
  - `TestDeadlineSleepTable`: start 12:00, deadline 50 min, expiry 13:00: 50 min; expiry 12:40: 39 min 30 s; expiry 12:00:20: −10 s; spec §5.5's PENDING case (grant at 12:00, timer starting 12:12, deadline 50 min): 47 min 30 s, so the task ends by 12:59:30.
  - `TestClassifyStop`: table over (result error, codec exit, deadline exit): (`no_video`, 1, 143) `no_video`; (`bogus`, 1, 143) `engine_failed`; ("", 75, 143) `grant_expired`; ("", 137, 0) `deadline_exceeded`; ("", 2, 143) `engine_failed`; ("", nil, nil) `engine_failed`.
  - `TestParseResult`: a success result round-trips; wrong execution, version 2, unknown error code, a missing or extra output name, a 0-byte or over-5-GiB output, and 64 KiB + 1 bytes are each refused.
  - `TestTransfersURLEscapesKeys` (Review Focus 1, `payload_test.go`): a source URL built for key `uploads/IMG 0001 (1).MOV` ends `/uploads/IMG%200001%20%281%29.MOV?`, and its parsed query equals, as a multiset of key and value pairs, the query of the presigned URL it was compacted from (a fixture URL carrying `x-id=GetObject` and a token with `+`, `/` and `=`); `X-Amz-Security-Token` appears once. Plan 3 Task 9 repeats this against the real SDK presigner and MinIO.
  - `TestPayloadCarriesNoJobID` (spec §10): a payload built by `mediatest.FakeGrants` for a known job holds neither the job id nor the strings `account` or `app` as keys; the bucket name in the hosts is the one exception (reported to Paul, see plan 3's rollout notes).
  - `TestWorstCasePayloadFits`: a payload with a 512-byte key of 3-byte UTF-8 runes, a 1,400-character token, 64-hex signatures and an `x-id` in every transfer's query marshals, inside the RunTask override structure plan 3 builds (`{"containerOverrides":[{"name":"codec","environment":[{"name":"CARLOS_MEDIA_JOB","value":…}]},{"name":"deadline","environment":[…two values…]}],"ephemeralStorage":{"sizeInGiB":48}}`), to at most `MaxOverrideBytes`.
- [ ] **Step 2:** Run `go test ./internal/media/... -count=1`. Expected: FAIL (undefined).
- [ ] **Step 3:** Implement `internal/media` and `mediatest`. `JobID`: `hex.EncodeToString(sum[:16])`. Then declare `internal/mediajobs` with every body returning `errNotImplemented`, and run the Step 1 command. Expected: PASS.
- [ ] **Step 4: Write the simulation** in `internal/sim/mediajobs` (model `internal/sim/regionha`'s shape: `runSeed(seed int64, trace bool) *world`, `MEDIASIM_SEEDS` (default 200) and `MEDIASIM_SEED=n` to replay one seed with its trace, `TestSeedDeterministic`). The world: an in-memory SQLite database per seed (`file:mediasim<seed>?mode=memory&cache=shared`, `SetMaxOpenConns(1)`, `mediajobs.Schema` applied), a fake clock starting 2026-11-16T00:00:00Z, a `FakeEngine`, `FakeGrants`, a fake `StoreGuard` over a map of store records (incarnation, writes-denied) with a real `sync.Mutex` per app, two accounts each with two apps, allowances drawn per seed from {0, 20, 30, 600} minutes, and a `*mediajobs.Jobs`. Each step picks one action by weight: submit (random preset, class, size from 1 KiB to 50 GiB, key from a pool of six, two of which are overwritten with a new ETag mid-run); `Track`; `Recover`; `DispatchNext` for a random class, holding the returned launch; `Launch` of a held launch; script a launch rejection (retryable or final) or an ambiguous error (created or not); engine start, start failure, finish with exit 0 (the fake writes the result object and three outputs for that execution; one finish in five is hostile, reporting a duration of −1 ms, 0, the grant plus 1 ms, `math.MaxInt64`, or 1 ms against a long runtime; one in twenty writes a result over 64 KiB), exit 1 with a handler error, exit 75 with no result; misconfigure a class's revision (paired with a console restart, so queued rows meet the unsafe revision with no new POST); deadline fires exactly at `deadline_s` or at a random instant inside the 30 s grace; expire a stopped record older than retention; console restart (drop held launches, build a new `Jobs` on the same database); `Cleanup`; `Prune`; app purge (lock, `Retire(Scope{acct, app})`, stop tasks; refused while pending, the purge then retried later); store destroy (same, refused while pending) and recreate with a new incarnation; toggle writes-denied; advance the clock by 1 s to 2 h. After every step `check(w)` evaluates I1 to I8 from raw SQL rows and the fakes' records with its own arithmetic (never by calling `mediajobs.Usage`), keeping a snapshot to detect I2 and I4 across steps.
- [ ] **Step 5: Write the witnesses** (`witness_test.go`):
  - `TestCheckerCatchesEachInvariant`: for each of I1 to I8, a world brought to a clean state, then one direct SQL or fake write that violates exactly that invariant (a `running` row with `settled` 1 and no state change for I2, a deleted unsettled row for I4, a done row whose output key was also granted to another execution for I5, …); the checker reports that invariant's id and no other.
  - Named interleavings, each a fixed action list: `TestWitnessCrashAfterLaunchTaskFinishesBeforeRecovery` (ambiguous-created, finish exit 0, restart, `Recover`, `Track`: `done`, charged ECS's time); `TestWitnessRejectedVersusAmbiguous` (a final rejection: `failed engine_unavailable` uncharged at once; a retryable one: back to `queued` once, `failed engine_unavailable` the second time; ambiguous-not-created: `engine_lost` charged the full bound after retention); `TestWitnessDeadlineExactAndInsideGrace`; `TestWitnessStoreDestroyRefusedWhileRunning`; `TestWitnessRestartStartsNoFifthTask` (with `short=4`, four running, restart: no fifth dispatch until one stops); `TestWitnessTwentyMinutesLeft` (§9: an account at 20 minutes left submits a long audio file and a video; never reserved or charged past 20); `TestWitnessHostileResults` (one row per hostile duration: −1 and grant + 1 ms and `math.MaxInt64` end `failed engine_failed` charged ECS's runtime; 0 and 1 ms against a 9-minute runtime end `done` charged by their duration, 0 and 1 ms (A2), with `charged_ms` still the 9-minute runtime; none above its reservation); `TestWitnessUnsafeRevisionAfterRestart` (a queued row, a restart with the class's revision lacking the `START` dependency: no `Run`, the row stays `queued`, nothing reserved).
- [ ] **Step 6:** Run `go test ./internal/sim/mediajobs/ -count=1`. Expected: FAIL: `TestMediaJobs` and the named witnesses fail on `errNotImplemented`; `TestCheckerCatchesEachInvariant` and `TestSeedDeterministic` pass.
- [ ] **Step 7:** Commit (local only; do not push until Task 2 is green): `media: shared types, job API and lifecycle simulation`.

---

### Task 2: The `media_jobs` table and its transitions **[Astra: billing, termination]**

**Files:**
- Modify: `internal/mediajobs/jobs.go`, `internal/mediajobs/schema.go`
- Create: `internal/mediajobs/dispatch.go`, `track.go`, `retire.go`, `metering.go`, `jobs_test.go`

**Interfaces:**
- Consumes: Task 1's declarations and fakes.
- Produces: Task 1's `mediajobs` API, implemented. Schema (`Schema`):
  ```sql
  CREATE TABLE IF NOT EXISTS media_jobs (
    account TEXT NOT NULL, app TEXT NOT NULL, incarnation TEXT NOT NULL, job_id TEXT NOT NULL,
    key TEXT NOT NULL, etag TEXT NOT NULL, bytes INTEGER NOT NULL, preset TEXT NOT NULL,
    class TEXT NOT NULL, bucket TEXT NOT NULL, state TEXT NOT NULL, submitted_at INTEGER NOT NULL,
    execution_id TEXT NOT NULL DEFAULT '', task_arn TEXT NOT NULL DEFAULT '',
    dispatched_at INTEGER NOT NULL DEFAULT 0, granted_s INTEGER NOT NULL DEFAULT 0,
    deadline_s INTEGER NOT NULL DEFAULT 0, task_stopped INTEGER NOT NULL DEFAULT 1,
    start_failures INTEGER NOT NULL DEFAULT 0, charged_ms INTEGER NOT NULL DEFAULT 0,
    settled INTEGER NOT NULL DEFAULT 0, source_ms INTEGER NOT NULL DEFAULT 0,
    result TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
    cleanup_due INTEGER NOT NULL DEFAULT 0, retired_at INTEGER NOT NULL DEFAULT 0,
    ended_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account, app, incarnation, job_id));
  CREATE INDEX IF NOT EXISTS media_jobs_live ON media_jobs (task_stopped, state);
  CREATE INDEX IF NOT EXISTS media_jobs_by_account ON media_jobs (account, ended_at);
  CREATE INDEX IF NOT EXISTS media_jobs_queue ON media_jobs (state, class, submitted_at);
  ```
  Times are Unix milliseconds; `task_stopped` starts 1 so a queued row never counts toward capacity.

Rules the tests pin (spec §5.3, §7):
- Every transition is one transaction whose `UPDATE` carries its own guard below; a guard that matches no row is a dropped result, logged, not an error. Every guard names the row by `(account, app, incarnation, job_id)` and, where it has one, `execution_id`:

  | Transition | Guard |
  |---|---|
  | dispatch | `state = 'queued' AND retired_at = 0` |
  | task recorded, recovered ARN saved | `state = 'running' AND task_arn = '' AND task_stopped = 0` |
  | launch rejected, never started | `state = 'running' AND task_stopped = 0 AND settled = 0` (a retired row goes to `failed retired`, settled, uncharged, never back to `queued`) |
  | stopped, success | `state = 'running' AND task_stopped = 0 AND settled = 0 AND retired_at = 0`; when it matches nothing because the row was retired meanwhile, the failure row below runs with `retired` |
  | stopped, failure; unknown | `state = 'running' AND task_stopped = 0 AND settled = 0` |
  | retire | `retired_at = 0`, any state; the queued part also `state = 'queued'` |
  | cleanup | `cleanup_due > 0 AND cleanup_due <= now AND task_stopped = 1` (settled rows included) |
  | prune | the `Prune` rule below |
- Dispatch, per class: deployment count of `execution_id != '' AND task_stopped = 0` for that class under its cap; candidates are non-retired `queued` rows of the class from accounts under their per-class cap, ordered by the account's `MAX(dispatched_at)` (never dispatched first), then `submitted_at`. Before anything is reserved, `Engine.CheckRevision(ClassKey{row.Preset, class})`: an error leaves every queued row of that class key queued for this pass and is logged (the revision `Run` will use is the one just checked). Lock the row's app, `Stores.Current`: absent or another incarnation fails the row `store_changed`, `WritesDenied` fails it `store_writes_denied`, both uncharged and settled. Then in one transaction: recount capacity; compute `R = 2·limit·600000 − (charged + reserved)` units for the account this UTC month (no limit: unbounded); `granted_ms = min(class granted, R/w)`, `deadline_ms = min(class deadline, R/w − 30000)`, both floored to whole seconds; under `MinDeadline` the row waits when the account has another execution with `task_stopped = 0`, else fails `allowance_exceeded` uncharged; otherwise `running`, a new execution id, `dispatched_at`, `granted_s`, `deadline_s`, `task_stopped = 0`. `GrantedBy` is `class` when the class figure was the smaller or equal.
- `Launch` (`type Launch struct` carries the dispatched `Job` and its `GrantedBy`, unexported; a restart drops it and the row goes to recovery): `Grants.Grant` (an error is a definitive rejection, retryable); build the payload with `JobLimits{SourceBytes: MaxBytes(preset), GrantedMS: granted_s·1000, GrantedBy, MaxMS: VideoMax or AudioMax, MaxHiMS: VideoMaxHi or 0, OutputBytes: MaxPutBytes}` and `Expiry` = the grant's; `Engine.Run` with `DeadlineS`, `GrantExpiry` and `EphemeralGiB(bytes)`. `*Rejected` or a grant error: in one transaction `task_stopped = 1`, `start_failures + 1`, then "never started" with the rejection's `Retryable`. Any other error: leave the row (recovery). Success: record `task_arn`.
- Never started (from `Track`, always retryable; from `Launch`, as the rejection says): back to `queued` uncharged when retryable and `start_failures` is now 1; otherwise `failed engine_unavailable`, settled, `charged_ms = 0`, no cleanup.
- `Track`: `Describe` every row with `task_stopped = 0` and an ARN; a retired row still running gets `Stop` (outside any transaction). Stopped with no start time: never started. Stopped with codec exit 0, not retired: `ReadResult`, `ParseResult`, require `0 <= Result.Source.DurationMS <= granted_s·1000` (both sides `int64`; `granted_s` is at most 28,800, so the product cannot overflow), `Head` each output (`size` equal; result ETag empty or equal), then `done`, `charged_ms = StoppedAt − StartedAt`, `source_ms = Result.Source.DurationMS`, `result` = the result JSON, settled, `task_stopped`, `cleanup_due = now`, `ended_at = now`. A read error other than `ErrNotFound` and `ErrResultTooLarge` leaves the row for the next pass; after exit 0, `ErrResultTooLarge`, a missing or unparseable result, a duration outside that range, an output `Head` of `ErrNotFound`, or a size or ETag mismatch is `failed engine_failed`, charged ECS's time, cleaned like any failure. Any other stop, or a retired row: `failed` with `ClassifyStop` (`retired` for a retired row), charged ECS's time, settled, stopped, `cleanup_due = now`. Missing from `Describe` past `dispatched_at + deadline_s + 30 s + EngineRecordRetention`: `failed engine_lost`, `charged_ms = (deadline_s + 30) · 1000`, `cleanup_due = dispatched_at + GrantLifetime + GrantMintSlack`.
- `Recover`: a `running` row with no ARN: `ListByStartedBy(execution)`; found: save the ARN in its own transaction, then nothing else this pass; not found past the same retention bound: "unknown" as above. Never `Run` again.
- `Retire(scope)`: set `retired_at` on every non-retired row of the scope; a `queued` row becomes `failed retired`, settled, uncharged; then `Stop` every retired row with an ARN and `task_stopped = 0`; return the count of the scope's rows with `task_stopped = 0`. With a nil engine and such rows, return that count without stopping.
- `Cleanup`: rows with `cleanup_due` in (0, now] and `task_stopped = 1`: `DeleteResult`, and for a non-`done` row `DeleteOutputs` of its three keys; then `cleanup_due = 0`.
- `Prune`: delete rows `settled = 1 AND task_stopped = 1 AND cleanup_due = 0 AND (retired_at > 0 OR state = 'failed') AND ended_at < now − FailedRetention`.
- Metering, units this UTC month: `done` ended this month: `w·source_ms`; other settled rows ended this month: `w·charged_ms`; `running` unsettled rows: `w·max(granted_s, deadline_s+30)·1000`. `ChargedMinutes` = ceiling of settled units ÷ 600000.

- [ ] **Step 1: Write the failing tests** (`jobs_test.go`, fakes from Task 1, an in-memory database):
  - `TestSubmitIsIdempotent`: two submits of one id answer the same job; the second `created == false`.
  - `TestDispatchFitsTheReservation`: limit 30, so R = 2·30 = 60 min = 3,600 s at w = 1; a long video: `granted_s = min(7200, 3600) = 3600`, `deadline_s = min(3000, 3600 − 30) = 3000`, reservation `max(3600, 3000 + 30) = 3600` s = 60 min; a second long video waits (R = 0, another execution running); after the first settles `failed` at 5 engine minutes, R = 55 min = 3,300 s and the second dispatches with `granted_s = min(7200, 3300) = 3300`, `deadline_s = min(3000, 3270) = 3000`.
  - `TestDispatchUnderThreeMinutes`: R of 2 min with nothing running fails `allowance_exceeded` uncharged; with another execution running it stays `queued`.
  - `TestClassesDispatchSeparately` (§9): both long places taken, an account's own long row waiting: its short row dispatches at once.
  - `TestCapacityHeldUntilStopped`: a retired running row keeps its place until `Describe` reports it stopped.
  - `TestLaunchRejectedThenUnavailable`, `TestNeverStartedRetriesOnce`, `TestAmbiguousLaunchRecovers`, `TestUnknownChargesFullBound`, `TestRetiredRowNeverCommitsDone`, `TestResultForAnotherExecutionDropped`, `TestOutputSizeMismatchFails`, `TestCleanupSkipsDoneOutputs`, `TestPruneKeepsObligations`.
  - `TestChargeLandsInTheMonthItEnded` (Review Focus 4): dispatched 2026-11-30T23:58Z, finished 2026-12-01T00:03Z: `Usage` for November counts its reservation before the finish and nothing after; December counts its charge.
  - `TestWritesDeniedBetweenSubmitAndDispatch` (Review Focus 5): writes-denied set after submit: `failed store_writes_denied`, uncharged; set while running: the row commits `done`.
  - `TestAudioWeighsATenth`: a done 60-minute audio job with a 3-minute runtime is `0.1 · 60 = 6` charged minutes; a running long audio row reserves `0.1 · max(28800, 3000 + 30)` s = 2,880 s = 48 minutes.
  - `TestDoneChargedByDuration` (F6, A2): a done video reporting 2 min after a 9-minute runtime is charged 2 min, and its `charged_ms` keeps the 9-minute runtime (I3); one reporting `granted_s·1000 + 1` ms is `failed engine_failed`, charged its runtime.
  - `TestDispatchRefusesUnsafeRevision` (F5): `FakeEngine.Misconfigure(video-720p/short, "depends_on")` after submit and a new `Jobs` (restart): `DispatchNext` returns nil, no `Run`, no reservation; the audio rows still dispatch.
  - `TestOversizedResultSettles` (F15): exit 0 with `ErrResultTooLarge`: `failed engine_failed` on the first `Track`, charged ECS's runtime, capacity freed, outputs and result deleted by `Cleanup`.
  - `TestCleanupOfSettledRows` (F7): `done` and `failed` rows (settled) get `cleanup_due` cleared and the right objects deleted.
  - `TestRetiredBetweenValidationAndCommit` (F7): a test hook (`var beforeSuccessCommit func()`, nil in production) runs `Retire` after the result and outputs validate: the row ends `failed retired`, never `done`, charged ECS's runtime.
- [ ] **Step 2:** Run `go test ./internal/mediajobs/ -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Every transaction uses `BeginTx` and its `*sql.Tx` throughout; network calls happen between transactions.
- [ ] **Step 4:** Run `go test ./internal/mediajobs/ ./internal/sim/mediajobs/ -count=1`. Expected: PASS, including `TestMediaJobs` at 200 seeds and every witness. Then once, `MEDIASIM_SEEDS=3000 go test ./internal/sim/mediajobs/ -run TestMediaJobs -count=1`, and record the seed count and time in the commit body.
- [ ] **Step 5:** Commit: `media: the job table, its transitions and the pass`. Astra reviews Tasks 1 and 2 together (billing, termination; the brief names I1 to I8 and asks for an interleaving the sim does not reach).

---

### Task 3: Store provenance, incarnation and verification **[Astra: security gate, production storage]**

**Files:**
- Modify: `internal/objstore/objstore.go` (`Record`, :154-185; new `Conversion` block), `internal/objstore/provisioner.go` (the optional interface below), `internal/objstore/aws.go` (`EnsureBucket`, :293-306), `internal/objstore/memprovisioner.go` (:67), `internal/objstore/walk.go` (step 3, :330-334), `internal/objstore/walk_test.go`
- Create: `internal/storecfg/storecfg.go`, `internal/storecfg/fake.go`, `internal/storecfg/storecfg_test.go`
- Create: `internal/console/mediastore.go`, `internal/console/mediastore_test.go`

**Interfaces:**
- Produces in `internal/objstore`: `type Conversion struct{ Incarnation string \`json:"incarnation"\`; Minted bool \`json:"minted,omitempty"\`; VerifiedAt *time.Time \`json:"verified_at,omitempty"\`; Uploads *Uploads \`json:"uploads,omitempty"\` }`, `type Uploads struct{ Origins []string \`json:"origins"\`; CORSHash, LifecycleHash string; At time.Time; By string }` (json `cors_hash`, `lifecycle_hash`, `at`, `by`), field `Record.Conversion *Conversion \`json:"conversion,omitempty"\`` (additive; `release.PurgeApp`'s local struct ignores it, asserted by a new `TestPurgeGuardIgnoresConversionBlock`). `func NewIncarnation() (string, error)` (32 hex). `type BucketCreator interface{ CreateNewBucket(ctx context.Context, name string) (region string, created bool, err error) }`, implemented by `awsProvisioner` (`created` true only when `CreateBucket` itself returned success outside `us-east-1`; `BucketAlreadyOwnedByYou`, and `us-east-1`'s bare success, which AWS also gives an owner re-creating, are `created == false`) and by `MemProvisioner` (which gains `PreExisting map[string]bool`). Step 3 of the grant walk calls `CreateNewBucket` when the provisioner implements it, else `EnsureBucket` with `created == false` (the console's claim wrappers do not implement it, so they always verify). Only `created == true`, on a record with no `Conversion` block yet, earns `Conversion{Incarnation, Minted: true}`, written in the walk's next record write; anything else (an adopted bucket, a pre-existing bucket under the minted name, a crash and re-run after the create) stays unminted and goes through verification.
- Produces in `internal/storecfg` (stdlib and `internal/objstore` only):
  - `type Facts struct{ Owner, Region, Encryption, Versioning string; HasPolicy bool; CORS, Lifecycle []byte }` (`Encryption` is the default rule's algorithm, `""`, `AES256` or `aws:kms`; `CORS` and `Lifecycle` the canonical JSON of what the bucket holds, nil when none).
  - `type Buckets interface{ Inspect(ctx context.Context, bucket string) (Facts, error); PutUploads(ctx context.Context, bucket string, origins []string) error; DeleteUploads(ctx context.Context, bucket string) error }`.
  - `func UploadsCORS(origins []string) []byte` and `func UploadsLifecycle() []byte`: the canonical JSON of the one rule each (CORS: methods `GET`, `HEAD`, `PUT`, headers `*`, expose `ETag`, max age 3600, the origins sorted; lifecycle: id `carlos-abort-multipart`, empty prefix, `AbortIncompleteMultipartUpload` after 1 day, enabled). `func Hash(b []byte) string` (hex SHA-256).
  - `func Verify(f Facts, want Want) (check string)`: `""` or the first failing check of `name`, `owner`, `region`, `encryption`, `versioning`, `policy`, `lifecycle`, `cors`, where `type Want struct{ Bucket, MintedName, Account, Region string; Uploads *objstore.Uploads }`: name equals `MintedName`; owner equals `Account`; region equals; encryption `AES256`; versioning `""`; no policy; lifecycle nil or its hash equals `Uploads.LifecycleHash`; CORS nil or its hash equals `Uploads.CORSHash`.
  - `type Fake struct{ Facts map[string]Facts; … }` implementing `Buckets`.
- Produces in `internal/console`: `Config.StoreConversion bool` (`CARLOS_STORE_CONVERSION=1`), `Config.StoreBuckets storecfg.Buckets`, `Config.StoreAccountID string` (the deployment's AWS account id, set by plan 3), and `func (s *Server) mediaStoreEligible(ctx context.Context, acct *Account, app string) (rec *objstore.Record, code, check string, err error)`, called with the walk lock held: no record or no `Provisioned` → `no_store`; `Conversion` with `Minted` or `VerifiedAt` → eligible; otherwise `Inspect` and `Verify`; a pass writes `Conversion{Incarnation: NewIncarnation(), VerifiedAt: now}` (keeping any `Uploads`) through `objstore.PutIn` with the record's ETag; a failure answers `store_unverified` and the check, and writes nothing.

- [ ] **Step 1: Write the failing tests:** `TestFirstGrantRecordsMinted`, `TestAdoptedUnderMintedNameIsNotMinted`, `TestPreExistingMintedNameIsNotMinted` (F3: `MemProvisioner.PreExisting` holds the minted name, no `adoptBucket`: no `Minted`; then, in the console, `storecfg.Fake` gives that bucket SSE-KMS and then a foreign policy: the door answers `store_unverified` with `encryption`, then `policy`), `TestRerunAfterCreateIsNotMinted`, `TestAWSCreateNewBucketTable` (stub S3: success → created; `BucketAlreadyOwnedByYou` → not created; `us-east-1` success → not created), `TestPurgeGuardIgnoresConversionBlock` (objstore); `TestVerifyTable` (one passing `Facts` and one failure per check, in the order above; SSE-KMS → `encryption`; `Suspended` → `versioning`; a lifecycle equal to `UploadsLifecycle()` with a matching recorded hash passes, with no record fails `lifecycle`); `TestUploadsCORSIsCanonical` (origin order does not change the bytes); `TestEligibleVerifiesOnceAndRecords`, `TestEligibleRefusalWritesNothing`, `TestRecreatedStoreHasANewIncarnation` (console, with `storecfg.Fake`).
- [ ] **Step 2:** Run `go test ./internal/objstore/ -run 'TestFirstGrantRecordsMinted|TestAdoptedUnderMintedName|TestPreExistingMintedName|TestRerunAfterCreate|TestAWSCreateNewBucket|TestPurgeGuardIgnoresConversion' -count=1 && go test ./internal/storecfg/ -count=1 && go test ./internal/console/ -run 'TestEligible|TestRecreatedStore|TestPreExistingMintedName' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun Step 2's command and `go test ./internal/objstore/ -run 'TestPurgeGuard|TestGrant' -count=1`. Expected: PASS.
- [ ] **Step 5:** Commit: `objstore: store incarnation and conversion provenance`.

---

### Task 4: The refusal gate **[Astra: security gate]**

**Files:**
- Create: `internal/media/gate.go`, `internal/media/gate_test.go`

**Interfaces:**
- Produces: `type TaskDefinition struct{ ARN, TaskRoleARN, PIDMode, CPUArchitecture string; Containers []ContainerDef }`, `type ContainerDef struct{ Name, Image, User string; Essential, ReadOnlyRoot, DropsAll bool; StopTimeout *int; DependsOn []Dependency; Volumes []string }`, `type Dependency struct{ Container, Condition string }`, and `func CheckTaskDefinition(td TaskDefinition) error` returning `*Misconfigured{Revision: td.ARN, Check: …}` for the first failing check, in order: `containers` (exactly `deadline` and `codec`), `essential` (both), `depends_on` (`codec` depends on `deadline` with `START`; `deadline` depends on nothing), `stop_timeout` (both exactly 30), `task_role` (empty), `pid_mode` (empty), `shared_volume` (no volume name in both containers' lists), `image` (equal and containing `@sha256:`), `user` (both set and not `0`, `root` or `0:…`), `read_only` (both), `capabilities` (both drop `ALL`), `arm64` (`ARM64`). Plan 3's adapter fills `TaskDefinition` from `DescribeTaskDefinition` and caches the verdict per revision ARN.

- [ ] **Step 1: Write the failing test** `TestCheckTaskDefinition`: the module's intended definition passes; one mutation per check fails with that check's name (no `dependsOn`; `condition: COMPLETE`; deadline also depending on codec; stop timeout 29 and nil; a task role; `pidMode: task`; a volume in both; `:latest` instead of a digest; two different digests; user `0`; writable root; capabilities not dropped; `X86_64`).
- [ ] **Step 2:** Run `go test ./internal/media/ -run TestCheckTaskDefinition -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS.
- [ ] **Step 5:** Commit: `media: refuse an engine task definition that loosens the deadline`.

---

### Task 5: The door **[Astra: security gate]**

**Files:**
- Create: `internal/console/apimedia.go`, `internal/console/media_copy.go`, `internal/console/medialimit.go`, `internal/console/mediawire.go`, `internal/console/apimedia_test.go`
- Modify: `internal/console/routedecls.go` (after :1032), `internal/console/server.go` (Config beside `PDFEngine`, :812-814; `NewServer` defaults beside :1954-1958 and construction beside :2005), `internal/console/store.go` (append `mediajobs.Schema` after the `pdf_renders` statements, :378-393), `internal/console/store_gate.go` (beside :238), `internal/console/testdata/claim-routes.txt`, `internal/console/claim_invariant_fixtures_test.go`

**Interfaces:**
- Consumes: Tasks 1 to 4; `apiAccountApp` (`internal/console/apicli.go:47`), `storeWalks.lock`, `jsonErrorCode` (`authcli.go:631`), `readJSONStrictLimit`.
- Produces: `Config.MediaEngine media.Engine`, `Config.MediaGrants media.Grants`, `Config.MediaLimits media.Limits`, `Config.MediaRegion string`, `Config.MediaImage media.ImageInfo`; `s.media *mediajobs.Jobs` (built in `NewServer` over `s.store.db` always; `Deps.Engine` nil when unconfigured); `func (s *Server) handleAPIMediaSubmit(w http.ResponseWriter, r *http.Request)`, `handleAPIMediaGet`; `type mediaJobAnswer struct` (the GET shape below); `func mediaText(key string, args ...any) string`; `func newMediaLimiter(l media.Limits) *mediaLimiter` with `acquire(account string, now time.Time) *mediaRefusal` (token bucket, PDF limiter's shape); `func (s *Server) mediaAllowance(ctx context.Context, account string) (int64, error)` (planExempt → 0; no catalog → `MediaLimits.AccountMinutes`; else `MediaMinutesMonth`, 0 when at least `sponsorMost`; Task 6 adds the field, this task reads it through a stub returning 0 until then); `type consoleStoreGuard struct{ s *Server }` implementing `mediajobs.StoreGuard` over `storeWalks` and `objstore.GetIn(…, "")`.
- `store_gate.go`: `"media_jobs": {Sqid: "account", App: "app", Refuse: "media conversion requires claims mode off"}`.
- POST checks, in order, each before any row is written (spec table, plus three this plan places): `HostClaim` → 503 `claims_console` (`media.claims_console`; spec §11 A1); `MediaEngine == nil` → 503 `not_configured`; body not strict JSON → `readJSONStrictLimit`'s 400; `!ValidKey` → 400 `bad_key`; preset → 400 `unknown_preset`; class not `""`, `short`, `long` → 400 `unknown_class`; then under `storeWalks.lock(acct, app, "")`: `mediaStoreEligible` (`no_store` 409, `store_unverified` 409 with the check's phrase); `Provisioned.Region != MediaRegion` → 409 `no_engine_in_region`; `WritesDenied` → 402 `store_writes_denied`; `Grants.Head`: `ErrNotFound` 404 `source_not_found`, `ErrDenied` 409 `source_unreadable`; size 0 or over `MaxBytes(preset)` → 413 `source_too_large`; resolve the class (`PickClass`) and the job id; **an existing row → 200 with it** (no further check); `Engine.CheckRevision(class)` → 503 `engine_misconfigured`; plan cap: `ChargedMinutes` at least twice the allowance → 402 `plan_limit` with `capMessage("cli.cap.media_minutes", used, limit)`; `Counts`: account active at `AccountActive` → 429 `too_many_jobs` (`Retry-After: 30`); deployment queued at `Queue` → 503 `queue_full` (`Retry-After: 60`); limiter → 429 `rate_limited` (`Retry-After` = seconds to the next token); then `Submit` and 202.
- GET: `apiAccountApp`, then the store record's current incarnation (no lock); `Lookup`; absent or retired → 404 `job_not_found`.
- Answer (both doors): `{"id","state","key","preset","class","submitted_at"}`, plus on `failed` `"error": {"code","message"}` (message `mediaText("media.job."+code, …)`; `source_too_long` and `needs_long_class` filled with the limit as `2h0m`→`2 hours` by `mediaDuration`), plus on `done` `"source": {"duration_ms","width","height","video_codec","audio_codec"}`, `"ffmpeg"`, and `"outputs": [{"key","bytes","etag","content_type","width","height"}]` with `key` = `OutputPrefix(…) + name`.

- [ ] **Step 1: Write the failing tests** (`apimedia_test.go`, `mediatest` fakes, `storecfg.Fake`, the PDF door tests' fixture shape):
  - `TestDoorRefusalOrder`: one subtest per row, each set up so every earlier check passes; status, code and deck message asserted; `media_jobs` has zero rows after each.
  - `TestDoorKeysPeopleActuallyUpload` (Review Focus 1): the four phone-style keys answer 202, echo the key byte for byte, and the fake engine's payload source URL fetches that object from `FakeGrants`; `x/../derived/y.mov` is 400 `bad_key`.
  - `TestRepeatPostIsNotRateLimited` (Review Focus 3): 50 POSTs of one key within a second: one 202, 49 200s with the same id, one `Submit` row, zero 429s.
  - `TestDoorOtherAppOrAccount`: a Service token bound to `shop` on `/apps/{acct}/blog/media/conversions` and an account-wide token of another account both get 404, and the fake grants see no `Head`.
  - `TestDoorInfectedSourceWithEnforcementOff` (§9): the store record has no `Enforce`, the object is tagged infected in `FakeGrants`: 409 `source_unreadable`.
  - `TestGetHidesRetiredAndOtherIncarnations`, `TestGetDoneAnswerShape`, `TestGetFailedMessageComesFromTheDeck` (a result whose error is `no_video`: the answer's message is the deck's, whatever text the result carried).
  - `TestMediaDoorsRefuseOnHostClaim`: `HostClaim` true → 503 `claims_console` with the deck's `media.claims_console`, for POST and GET, and no row.
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'TestDoor|TestRepeatPost|TestGet|TestMediaDoors' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Register `{Pattern: "POST /api/cli/apps/{account}/{app}/media/conversions", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIMediaSubmit}` and the GET with `{id}`. Add both to `claim-routes.txt` and fixture them `claimRead("media conversion is refused on a host-claim console: the door answers 503 claims_console and writes nothing")`.
- [ ] **Step 4:** Run Step 2's command plus `-run 'TestClaimConsoleRouteCensus|TestEveryCLIDoorNamesItsRoles|TestClaimSQL|TestStoreGate'`. Expected: PASS.
- [ ] **Step 5:** Commit: `console: media conversion door`.

---

### Task 6: Allowance, metering and the plan cap **[Astra: billing]**

**Files:**
- Modify: `internal/plans/catalog.go` (`Limits` :53, `nonNegative` :364, `Effective` packs :425-439, `generous` :481), `internal/plans/catalog_test.go`
- Modify: `internal/console/plangrace.go` (:18, :25, :66, :75, :86), `internal/console/plangracepass.go` (:329-336, :473-474), `internal/console/planmeasure.go` (:62-64), `internal/console/billingusage.go` (:24, :29, :87, :136, :195), `internal/console/billingpage.go` (:731), `internal/console/billingpage_copy.go`, `internal/console/plancaps_copy.go`, `internal/console/plansponsor.go` (:92), `deploy/billing/sponsored-unlimited.json`, `internal/console/planexempt_test.go` (`planExemptSites`, :305-309)
- Create: `internal/console/planmedia.go`, `internal/console/planmedia_test.go`

**Interfaces:**
- Produces: `Limits.MediaMinutesMonth int \`json:"media_minutes_month,omitempty"\``; `Pack.Adds.MediaMinutesMonth` honoured in `Effective` through `addPack` and clamped by `ce.MediaMinutesMonth`; `const capMedia capID = "media"` (monthly, ceiling at 2x, `graceEnd` the 1st of next month, in `capOrder` after `capPDF`, in `usageCaps` with label `usage.label.media`); stage `media_refused` in `planStage` when `Used/2 >= MediaMinutesMonth`; `mediaAllowance` from Task 5 reading the real field; `measureCaps` puts `capMedia` with `ChargedMinutes` this month.

- [ ] **Step 1: Write the failing tests:** `TestLimitsMediaMinutesMonth` (JSON name, `nonNegative` refuses -1, `generous` takes the larger, a pack with `adds.media_minutes_month: 1000` adds 1,000 per unit up to the ceiling); `TestMediaAllowance` (limit 600: 600; exempt ops account: 0; sponsored: 0; no catalog with `account_minutes=45`: 45); `TestMediaCapLevels` (warn at 480 of 600, over at 601, ceiling at 1200; period the UTC month); `TestMeasureCapsMedia`; `TestDoorRefusesAtTwiceTheLimit` (in `apimedia_test.go`: 1200 charged minutes on limit 600 → 402 `plan_limit` with the deck's `cli.cap.media_minutes`, no row); the usage page test beside the PDF one shows `Media minutes` and `%d of %d media minutes this month`; `TestPlanExempt*` passes with `mediaAllowance` added to `planExemptSites`.
- [ ] **Step 2:** Run `go test ./internal/plans/ -run 'TestLimits|TestNewFieldsKeepOldIDs' -count=1 && go test ./internal/console/ -run 'TestMediaAllowance|TestMediaCap|TestMeasureCapsMedia|TestDoorRefusesAtTwice|TestPlanExempt|Usage' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. No catalog file changes here: the flagship's values (Free 30, Personal 600, Community 1,200, Business 12,000, the `media` pack of 1,000 minutes) are catalog data, set in plan 3's rollout with Paul's prices.
- [ ] **Step 4:** Rerun Step 2's command. Expected: PASS.
- [ ] **Step 5:** Commit: `plans: monthly media minutes, audio at a tenth`.

---

### Task 7: Retirement at every teardown **[Astra: termination, production storage]**

**Files:**
- Create: `internal/console/mediaretire.go`, `internal/console/mediaretire_test.go`
- Modify: `internal/console/appsettings.go` (between the lock at :1585 and `TeardownIn` at :1638), `internal/console/ownership.go` (`purgeOneStore` after the lock at :870; `deleteAccountNow` before `DeleteAccount` at :213), `internal/console/seedfinish.go` (after the lock at :170, before `TeardownIn` at :179)

**Interfaces:**
- Produces: `func (s *Server) mediaStoreRetire(ctx context.Context, acct, app, env string) (refusal string, err error)`: `""` at once for `env != ""`; otherwise `s.media.Retire(ctx, mediajobs.Scope{Account: acct, App: app}, now)` and, when `pending > 0`, `mediaText("media.retire_pending", app)`. The caller holds the walk lock. `func (s *Server) mediaAccountRetire(ctx context.Context, acct string) (string, error)` for account deletion (no lock: the account has no apps left).
- `claim_purge.go:719` stays as it is: media refuses claims mode, so no row exists there; the guard test lists it as exempt with that reason.

- [ ] **Step 1: Write the failing tests:** `TestStoreDestroyRefusedWhileATaskRuns` (§9: a running row, the destroy page: refused with the deck flash, `TeardownIn` not called, the fake engine got `Stop`; after `FakeEngine.Finish` and `Track`, the destroy succeeds); `TestRecreatedStoreMakesANewJob` (destroy, recreate, same key and bytes: a new job id row under the new incarnation, the old row invisible); `TestAppPurgeRetiresQueuedAndRunning` (§9: one queued and one running; the queued row `failed retired` uncharged at once, the running one stopped, charged ECS's time and cleaned; a new app of that name sees neither through GET); `TestSeedFinishRetires`; `TestAccountDeletionRetires`; `TestEveryStoreTeardownRetiresMedia` (a source guard: every `objstore.TeardownIn(` call in non-test `internal/console/*.go` is preceded in its function by `mediaStoreRetire(`, except `claim_purge.go`, listed with its reason).
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'TestStoreDestroyRefused|TestRecreatedStore|TestAppPurgeRetires|TestSeedFinishRetires|TestAccountDeletionRetires|TestEveryStoreTeardownRetiresMedia' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Each site refuses with its existing failure path (the flash `fail(…)`, `purgeOneStore`'s returned sentence, `finishSeedStore`'s error).
- [ ] **Step 4:** Rerun. Expected: PASS.
- [ ] **Step 5:** Commit: `console: retire media jobs before any store teardown`.

---

### Task 8: The pass worker and `GET /api/cli/system/media` **[Astra: production storage (cleanup deletes tenant objects)]**

**Files:**
- Create: `internal/console/mediapass.go`, `internal/console/mediapass_test.go`
- Modify: `internal/console/claim_workers.go` (map at :7-36), `internal/console/apisystem.go` (beside `handleAPISystemPDFGet`, :257), `internal/console/routedecls.go` (beside :1088), `internal/console/svcroutes_test.go` (`closedDoors` :115, count :1757 to 104), `testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_read_test.go` (:372)

**Interfaces:**
- Produces: `func (s *Server) StartMediaPass(ctx context.Context)`: returns at once when `MediaEngine == nil`; otherwise `s.media.Pass(ctx, time.Now())` through `s.jobs.Run(ctx, "StartMediaPass", …)` every `media.PassEvery`. Registered as worker `StartMediaPass`, fixtured `claimRead("off on a host-claim console: media conversion refuses claims mode and the worker returns at once")`.
- Produces: `GET /api/cli/system/media`, `svcrole.Set{}`, handler `handleAPISystemMediaGet` starting with `apiSystemStatusReader` like the PDF one, answering `{"configured": bool, "region": string, "image": {"digest","built_at","ffmpeg","age_days"}, "gates": {"video-720p/short": "ok" | "refused: <check>", …}, "queued": {"short","long"}, "running": {"short","long"}, "done_24h", "failed_24h", "failed_by_code_24h": {code: n}}`; gates from `CheckRevision` with a 5 s timeout each.

- [ ] **Step 1: Write the failing tests:** `TestMediaPassRunsTheLifecycle` (fakes: submit through the door, run the worker for three ticks with `FakeEngine.Start` and `Finish` between: GET says `done` with three outputs, the result object deleted, outputs kept); `TestMediaPassFailedCleansOutputs`; `TestSystemMediaStatus` (operator: shape and counts; non-operator person 403; Service token 404; unconfigured `configured:false`); the `closedDoors` equality test.
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'TestMediaPass|TestSystemMedia|TestEveryClosedDoor|TestClaim' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Rerun. Expected: PASS.
- [ ] **Step 5:** Commit: `console: media pass worker and system status`.

---

### Task 9: `carlos store uploads` **[Astra: production storage, security gate]**

**Files:**
- Create: `internal/console/apistoreuploads.go`, `internal/console/apistoreuploads_test.go`, `store_uploads.go` (root), `store_uploads_test.go`
- Modify: `internal/objstore/aws.go` (`storePolicyJSON` object Allow, :195-198), `internal/objstore/aws_test.go`, `internal/console/routedecls.go` (beside :980-985), `internal/console/scandeliver.go` (new helper beside `scanCallbackHost`, :280), `store.go` (root `storeCommand` children, :118-127), `apimode.go`, `parity/parity.tsv`, `docs/parity.md` (generated), `internal/console/testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`

**Interfaces:**
- Produces: `POST /api/cli/apps/{account}/{app}/store/uploads` and `GET` the same, `svcrole.Allow(svcrole.Admin)`. POST body `{"enabled": bool, "origins": [string]}`. Answer `{"enabled": bool, "origins": [string], "bucket_matches": bool, "mismatch": "" | "cors" | "lifecycle"}`.
- Enable, under the walk lock: `HostClaim` → 503 `claims_console` (spec §11 A1); `StoreConversion` false or `StoreBuckets` nil → 503 `uploads_not_configured`; origins: each `https://<host>` (lowercase host, no port, path, query or `*`) or `http://localhost:<1..65535>`, at most 8, deduplicated → 400 `bad_origin` / `too_many_origins`; none given → `s.appReadyPlatformHosts(ref)` as `https://` origins, 409 `no_hosts` when empty; `mediaStoreEligible` (409 `no_store` / `store_unverified`); then, whatever eligibility answered (a minted or earlier-verified store included), `Inspect` the bucket now and refuse 409 `store_unverified` with the `cors` or `lifecycle` phrase when its CORS or lifecycle is present and its hash is not the one `Conversion.Uploads` recorded (none recorded: any present configuration is foreign); `PutUploads`; record `Conversion.Uploads{Origins, CORSHash, LifecycleHash, At, By}`; re-run `objstore.GrantIn` for the store so its user's policy carries the two multipart actions. Disable: `DeleteUploads` only when `Inspect` shows the recorded hashes; clear `Uploads`. GET: `Inspect` and compare with the record.
- Produces: `func (s *Server) appReadyPlatformHosts(ref objstore.AppRef) ([]string, error)` (every ready, platform, non-canary, non-sidecar route host of the app, sorted; `scanCallbackHost`'s filter).
- `storePolicyJSON`: the object Allow gains `s3:AbortMultipartUpload` and `s3:ListMultipartUploadParts` for every store.
- CLI: `carlos store uploads enable --app <a> [--origin <o>]...`, `carlos store uploads status --app <a>`, `carlos store uploads disable --app <a>`, a `clireg` node `uploads` with three `raw` leaves; parity row `store-uploads	storage	gap	store uploads enable ; store uploads status ; store uploads disable		wp-email-storage		`.

- [ ] **Step 1: Write the failing tests:** `TestUploadsOriginsTable` (accepts `https://shop.example.com`, `http://localhost:3000`; refuses `http://shop.example.com`, `https://*.example.com`, `https://shop.example.com/`, `https://shop.example.com:8443`, `http://localhost`, `http://localhost:0`, nine origins); `TestUploadsEnableWritesOneRuleEach`; `TestUploadsDefaultOriginsArePrinted`; `TestUploadsRefusesForeignCORS` (a foreign CORS rule: 409 `store_unverified` with the `cors` phrase, nothing written); `TestUploadsReinspectsMintedAndVerifiedStores` (F4: a `Minted` store, and a store verified earlier, each given a foreign lifecycle rule after verification: enable refuses with `lifecycle`, `PutUploads` never called; an update of origins on a store whose CORS was changed by hand since enable: refused with `cors`); `TestUploadsDisableLeavesForeignRules`; `TestStorePolicyGrantsMultipartCleanup` (objstore: both actions in the object Allow; the tag Denys unchanged); `TestStoreUploadsVerbs` (root: the three leaves call the doors and print the deck lines).
- [ ] **Step 2:** Run `go test ./internal/console/ -run 'TestUploads' -count=1 && go test ./internal/objstore/ -run 'TestStorePolicy' -count=1 && go test . -run 'TestStoreUploadsVerbs' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. Run `make parity-doc`.
- [ ] **Step 4:** Rerun Step 2's command and `go test . -run 'TestParity|TestCLIProjection' -count=1 && go test ./internal/parity/ -count=1`. Expected: PASS. (`TestDeliveredContractMinio` runs on CI's MinIO step and must stay green with the new actions.)
- [ ] **Step 5:** Commit: `store: browser uploads verb, bucket CORS and multipart cleanup`.

---

### Task 10: `carlos media` and `carlos system media status`

**Files:**
- Create: `media_cli.go`, `media_cli_test.go` (root)
- Modify: `commands.go` (add `mediaCommand()` beside `storeCommand()`, :130), `system.go` (`systemMediaCommand()` beside `systemPDFCommand`, :698-720; usage text), `apimode.go` (client methods beside `systemPDFStatus`, :2248), `parity/parity.tsv` (beside :216), `docs/parity.md` (generated), `docs/site/cli.md` (headings below)

**Interfaces:**
- Produces: `carlos media convert <key> --app <a> [--preset audio-aac] [--class long] [--wait] [--account …] [--console …]` and `carlos media status <id> --app <a>`; `--wait` polls GET every 3 s until `done` or `failed`. Local `type mediaJobAnswer struct` mirroring Task 5's answer (root never imports `internal/media`). `func (a *apiSession) mediaConvert(ctx, acct, app string, body map[string]string) (mediaJobAnswer, int, error)`, `mediaJob(ctx, acct, app, id string)`, `systemMediaStatus(ctx)`. Parity rows `media-convert	apps	cli-only	media convert ; media status				Apps call the conversion door; the CLI is how a person tries it.` and `op-system-media	operator	operator	system media status				The media conversion engine.`.
- `docs/site/cli.md`: `### carlos media` (with `#### carlos media convert`, `#### carlos media status`) after `### carlos store`'s section, `#### carlos store uploads` after `#### carlos store scan` (:2005), `#### carlos system media status` after `#### carlos system pdf status` (:3173); each heading's text from the deck's docs rows (Task 11 drafts them; this task adds the headings with one approved sentence each).

- [ ] **Step 1: Write the failing tests:** `TestMediaConvertPrintsTheJob`, `TestMediaConvertWaitPollsUntilDone` (an `httptest` console answering queued, running, done), `TestMediaStatusFailedPrintsCodeAndMessage`, `TestPrintSystemMedia` (deck lines exactly; the 30-day warning from `age_days` 31).
- [ ] **Step 2:** Run `go test . -run 'TestMediaConvert|TestMediaStatus|TestPrintSystemMedia' -count=1`. Expected: FAIL.
- [ ] **Step 3:** Implement. `make parity-doc`.
- [ ] **Step 4:** Rerun with `TestParity|TestCLIProjection`, then `go test ./internal/docsite/ ./internal/parity/ -count=1`. Expected: PASS.
- [ ] **Step 5:** Commit: `cli: carlos media and carlos system media status`.

---

### Task 11: Docs: the media page, plans and residency

**Files:**
- Create: `docs/site/media-conversion.md`
- Modify: `docs/site/nav.json` (Reference section, beside the `pdfs` entry at :42, slug `media-conversion`), `docs/site/plans.md` (allowance sentence beside :37, caps list beside :84, the month bullet at :93, a ceiling bullet beside :100), `README.md` (one residency sentence where the PDF service is mentioned, :1341), `docs/superpowers/notes/media-conversion-copy-deck.md` (the docs rows)

The page, in order (spec §5.6, §5.7): what it does (G1, G2, the two presets and their outputs); the walkthrough for app `shop` on `shop.example.com`, verbatim from spec §5.7; the door, its body and the refusal table; job states and every job error; serving (proxy the playlist from the app's own origin, never redirect it; MP4 and poster by `Range` proxy or redirect to a presigned GET); browser uploads and the multipart recipe; deleting (`derived/<source key>/` with the source); limits and the allowance (classes, maximums, weights, twice the limit); the residency sentence: conversion happens in the store's region.

- [ ] **Step 1:** Draft every paragraph as deck rows `docs.media.*`, `docs.plans.media.*`, `docs.readme.media`. Run the copy-review skill and apply edits verbatim.
- [ ] **Step 2:** Write the files from the approved rows.
- [ ] **Step 3:** Run `go test ./internal/docsite/ -count=1`. Expected: PASS (nav, links, fences naming only existing verbs).
- [ ] **Step 4:** Commit: `docs: media conversion page, plans and residency`.

---

### Task 12: Census, record-write census and hand-off to plan 3

- [ ] **Step 1:** `git fetch origin && git merge origin/main`.
- [ ] **Step 2:** `make census-card`. Expected in-scope changes: `internal/objstore/objstore.go`, `walk.go`, `aws.go`; root `store.go`, `store_uploads.go`, `media_cli.go`, `commands.go`, `system.go`, `apimode.go`. Write `docs/superpowers/notes/census-claims-media-conversion.tsv` (each unit: what changed; no new root read) and run `make census-propose NAME=media-conversion CLAIMS=docs/superpowers/notes/census-claims-media-conversion.tsv`.
- [ ] **Step 3:** Run `go test ./internal/provision/ -run 'TestPlan9B8RecordWriteCensus' -count=1`. For each re-fingerprinted unit (expected: `internal/console/server.go` `NewServer`, `plangrace.go` `const#1`, the routedecls unit, `objstore` grant walk units), add a replacement entry to a new `internal/provision/media_conversion_census_test.go` layered on the current head inventory (the shape of `usage_attribution_390_census_test.go`), say in its comment what changed and that no record write moved, and point `TestPlan9B8RecordWriteCensus` at it. Rerun. Expected: PASS.
- [ ] **Step 4:** Run `go vet ./internal/media/... ./internal/mediajobs/... ./internal/storecfg/... ./internal/console/ ./internal/objstore/ ./internal/plans/` and `gofmt -l .`, and the cross-compiles `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...`. Expected: clean.
- [ ] **Step 5:** Commit: `census: media conversion console side`. Plan 3 continues on the same branch; the census verdict and the whole-branch review come at plan 3's end.

---

## Review log

Round 1 of at most 3: Astra against `99398b7d` (`docs/superpowers/plans/CODEX-FINDINGS-MEDIA-PLANS.md`), revise. Every citation was checked against the tree (and the S3 SDK module cache for F8) before it was accepted.

| Finding | Handling in this plan |
|---|---|
| F3 P1 `Minted` records intent | Accepted. Only a `CreateBucket` this walk made and that returned success earns `Minted` (`BucketCreator`); `BucketAlreadyOwnedByYou`, `us-east-1`'s bare success, a re-run and claim wrappers verify. Task 3, `TestPreExistingMintedNameIsNotMinted` with SSE-KMS and a foreign policy. |
| F4 P1 uploads overwrite foreign config | Accepted. Enable and update re-inspect CORS and lifecycle immediately before `PutUploads`, for minted and verified stores too. Task 9, `TestUploadsReinspectsMintedAndVerifiedStores`. |
| F5 P1 no revision check at dispatch | Accepted. `DispatchNext` checks the selected class key's revision before reserving. Task 2 `TestDispatchRefusesUnsafeRevision`; Task 1 `TestWitnessUnsafeRevisionAfterRestart` and a sim action. |
| F6 P1 untrusted durations | Accepted with Opus's settlement: `0 <= duration <= granted_s·1000` or `engine_failed`; a `done` job is charged `w × min(max(duration, ECS runtime), reservation)` (told to Paul). Global Constraints, Task 2, `TestWitnessHostileResults`, sim hostile finishes, I8 extended. Superseded in round 2: the charge is `w × source_ms` again (spec §11 A2); the bound stays. |
| F7 P1 transaction guards | Accepted. A guard per transition (table in Task 2), success requires `retired_at = 0`, cleanup covers settled rows. `TestCleanupOfSettledRows`, `TestRetiredBetweenValidationAndCommit`. |
| F8 P1 compaction drops `x-id` (plan 2 half) | Accepted. `Transfer.Query` keeps every non-shared parameter raw; `Transfers.Shared` holds only the four identical ones. Task 1 `TestTransfersURLEscapesKeys` compares query multisets; plan 3 Task 9 tests the real presigner and MinIO. |
| F12 P2 host-claim exclusion | Accepted in part. Host-claim is still live on `main` (`cmd/console/main.go:2042`), so the refusal stays, with its own code and copy (`claims_console`), and goes to Paul as an exception to G1 until the claims cleanup removes the mode. |
| F15 P2 oversized results retried | Accepted. `ErrResultTooLarge` is terminal `engine_failed`, charged ECS's runtime, cleaned. `TestOversizedResultSettles`. |
| F11 P1 wrong expected values | Plan 3's finding; in the same spirit this plan's reservation and audio tests now show their arithmetic, recomputed. |
| F1, F2, F9, F10, F13, F14, F16 | Plans 1 and 3; nothing here changes. |

Round 2: Astra (`docs/superpowers/plans/CODEX-FINDINGS-MEDIA-PLANS-R2.md`), plan 2 revise with P2 fixes only and no further round. Paul ruled on 2026-11-16 (spec §11 A1 and A2).

| Finding | Handling in this plan |
|---|---|
| R2-1 P1 endpoint proof | Plans 1 and 3; nothing here. |
| R2-2 P2 charging changed the approved policy | Accepted. A `done` job is charged `w × source_ms` again (A2); the 0 to `granted_s·1000` bound and the hostile-result witnesses stay, with a duration far below runtime now accepted and charged by its duration. A2 states the residual risk (a tenant who compromises the codec in their own job can under-report within the bound). `max(duration, runtime)` is gone from Global Constraints, metering and the tests. |
| R2-3 P2 host-claim unresolved | Accepted. The refusal is now the exception spec §11 A1 authorises; Global Constraints point there and "Paul has to rule" is gone. |
| R2-4 P2 foreign log group cleanup | Plan 1. |

Round 3, the last: Astra (`CODEX-FINDINGS-MEDIA-PLANS-R3.md`), no P1, review closed; plan 2 accepted, and its two P2s (the drill's log permission and cleanup) concern plans 1 and 3 only.
