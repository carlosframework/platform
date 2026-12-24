// Package media holds every name the console, the job table and the
// conversion engine share: the presets and classes, the job id, the
// output keys, the timing constants, the codec's payload and result
// schema, exit codes, error codes, and the Engine and Grants interfaces.
//
// It is a stdlib-only leaf. The design is
// docs/superpowers/specs/2026-11-16-video-conversion-design.md (§5, §7).
package media

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode/utf8"
)

// The presets (spec §5.1) and the classes (§7.1).
const (
	PresetVideo720p = "video-720p"
	PresetAudioAAC  = "audio-aac"

	ClassShort = "short"
	ClassLong  = "long"
)

// ClassKey names one row of the class table: a preset and a class.
type ClassKey struct{ Preset, Class string }

// String is "video-720p/short".
func (k ClassKey) String() string { return k.Preset + "/" + k.Class }

// ClassSpec is one row of the class table (spec §7.1).
//
// PickUpTo is the largest source the short class takes when no class is
// asked for (0 on a long row: any size). CPU is in ECS CPU units (1024 per
// vCPU) and MemoryMiB in MiB, as RunTask's overrides take them. Granted 0
// means the preset maximum (Limits.Granted). TakesAbove1080p is whether
// the class converts a video source above 1080p (Above1080p): only the
// long video class does; on the short one the codec answers
// needs_long_class (spec §11 A7: at 4 vCPU the spike converted 4K HDR at
// 0.27 times real time). Audio rows never meet one and leave it false.
type ClassSpec struct {
	Key             ClassKey
	PickUpTo        int64
	CPU             int
	MemoryMiB       int
	Deadline        time.Duration
	Granted         time.Duration
	TakesAbove1080p bool
}

var classes = map[ClassKey]ClassSpec{
	{PresetVideo720p, ClassShort}: {Key: ClassKey{PresetVideo720p, ClassShort}, PickUpTo: 1 << 30, CPU: 4 * 1024, MemoryMiB: 8 * 1024, Deadline: 15 * time.Minute, Granted: 10 * time.Minute},
	{PresetVideo720p, ClassLong}:  {Key: ClassKey{PresetVideo720p, ClassLong}, CPU: 16 * 1024, MemoryMiB: 32 * 1024, Deadline: 50 * time.Minute, TakesAbove1080p: true},
	{PresetAudioAAC, ClassShort}:  {Key: ClassKey{PresetAudioAAC, ClassShort}, PickUpTo: 256 << 20, CPU: 1 * 1024, MemoryMiB: 2 * 1024, Deadline: 10 * time.Minute, Granted: 2 * time.Hour},
	{PresetAudioAAC, ClassLong}:   {Key: ClassKey{PresetAudioAAC, ClassLong}, CPU: 2 * 1024, MemoryMiB: 4 * 1024, Deadline: 50 * time.Minute},
}

// Class is the row for k, false for an unknown preset or class.
func Class(k ClassKey) (ClassSpec, bool) {
	c, ok := classes[k]
	return c, ok
}

// PickClass resolves the class a job runs in. An explicit "long", or a
// source over the short row's PickUpTo, is long; anything else is short,
// so an explicit "short" above the threshold becomes long. An unknown
// preset gives "".
func PickClass(preset, requested string, bytes int64) string {
	short, ok := classes[ClassKey{preset, ClassShort}]
	if !ok {
		return ""
	}
	if requested == ClassLong || bytes > short.PickUpTo {
		return ClassLong
	}
	return ClassShort
}

// WeightTenths is a source's allowance weight in tenths: video 10, video
// above 1080p 20 (Paul's option A, 2026-11-20: such a minute counts
// twice; spec §11 A7), audio 1, so units = milliseconds × weight-tenths
// are always integers. An unknown preset weighs 0.
func WeightTenths(preset string, above1080p bool) int64 {
	switch preset {
	case PresetVideo720p:
		if above1080p {
			return 20
		}
		return 10
	case PresetAudioAAC:
		return 1
	}
	return 0
}

// ReserveWeightTenths is the weight a dispatched row of the class is
// reserved at: the most any source the class converts can weigh. Nothing
// is known of the source's picture before the probe, so the long video
// class reserves at the weight above 1080p; the short one never converts
// such a source (TakesAbove1080p) and reserves at video's. 0 for an
// unknown class.
func ReserveWeightTenths(k ClassKey) int64 {
	c, ok := classes[k]
	if !ok {
		return 0
	}
	return WeightTenths(k.Preset, c.TakesAbove1080p)
}

// ChargeWeightTenths is the weight a settled row of the class is charged
// at, from the probe's dimensions: above1080p counts only on a class that
// takes such a source, so the charge weight is never above
// ReserveWeightTenths(k). 0 for an unknown class.
func ChargeWeightTenths(k ClassKey, above1080p bool) int64 {
	c, ok := classes[k]
	if !ok {
		return 0
	}
	return WeightTenths(k.Preset, above1080p && c.TakesAbove1080p)
}

// OutputNames are the preset's three output files, in payload order; nil
// for an unknown preset.
func OutputNames(preset string) []string {
	switch preset {
	case PresetVideo720p:
		return []string{"video.mp4", "video.m3u8", "poster.jpg"}
	case PresetAudioAAC:
		return []string{"audio.mp4", "audio.m3u8", "peaks.json"}
	}
	return nil
}

// ContentType is the Content-Type an output is written with; "" for a
// name that is not an output.
func ContentType(name string) string {
	switch name {
	case "video.mp4":
		return "video/mp4"
	case "audio.mp4":
		return "audio/mp4"
	case "video.m3u8", "audio.m3u8":
		return "application/vnd.apple.mpegurl"
	case "poster.jpg":
		return "image/jpeg"
	case "peaks.json":
		return "application/json"
	}
	return ""
}

// JobID is the first 32 hex characters of SHA-256 over "v1", the key, the
// ETag (unquoted), the preset and the class, each followed by one zero
// byte (spec §5.2).
func JobID(key, etag, preset, class string) string {
	h := sha256.New()
	for _, part := range []string{"v1", key, etag, preset, class} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// NewExecutionID is 32 hex characters from 16 bytes of crypto/rand: RunTask's
// startedBy and its idempotency token.
func NewExecutionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// OutputPrefix is where one execution's outputs live:
// derived/<key>/<etag>/<preset>/<execution>/.
func OutputPrefix(key, etag, preset, execution string) string {
	return "derived/" + key + "/" + etag + "/" + preset + "/" + execution + "/"
}

// ResultKey is the result object's key in the deployment bucket.
func ResultKey(execution string) string {
	return "media-results/" + execution + ".json"
}

// ProgressKey is the progress object's key, beside the result's.
func ProgressKey(execution string) string {
	return "media-results/" + execution + ".progress.json"
}

// ValidKey reports whether key may name a source: non-empty, at most 512
// bytes, valid UTF-8, no byte below 0x20 and no 0x7f, no "." or ".."
// segment, and not under derived/.
func ValidKey(key string) bool {
	if key == "" || len(key) > 512 || !utf8.ValidString(key) {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] == 0x7f {
			return false
		}
	}
	if strings.HasPrefix(key, "derived/") {
		return false
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Timing and size constants (spec §5.3 to §7.3). EngineRecordRetention and
// MaxOverrideBytes are plan 1 measurements.
const (
	StopGrace             = 30 * time.Second
	GrantLifetime         = time.Hour
	GrantMintSlack        = 5 * time.Minute
	EngineRecordRetention = time.Hour
	MinDeadline           = 3 * time.Minute
	MaxDeadline           = 50 * time.Minute
	PassEvery             = 5 * time.Second
	FailedRetention       = 90 * 24 * time.Hour
	MaxResultBytes        = 64 << 10
	MaxOverrideBytes      = 8192
	MaxPutBytes           = 5 << 30
	ScratchFloorGiB       = 20
	ScratchHeadroom       = 8 << 30
)

// The source maximums the probe enforces (spec §7.1; the spike kept them,
// §11 A7). The deck's media.job.source_dimensions and source_frame_rate
// messages are filled from MaxDimensions and MaxFPS.
const (
	MaxDimensions = "3840x2160"
	MaxSide       = 4096
	MaxFPS        = 60
	// MaxPixels is MaxDimensions' pixel count: a source with more is
	// source_dimensions.
	MaxPixels = 3840 * 2160
)

// Above1080p reports whether a video source is above 1080p in either
// orientation: its long side over 1920 or its short side over 1080. Such a
// source has the VideoMaxHi duration maximum.
func Above1080p(width, height int) bool {
	long, short := width, height
	if short > long {
		long, short = short, long
	}
	return long > 1920 || short > 1080
}

// DeadlineSleep is how long the deadline container sleeps: until the
// earlier of start+deadline and expiry less the stop grace, measured from
// start. It may be zero or negative, when the container exits at once.
func DeadlineSleep(start time.Time, deadline time.Duration, expiry time.Time) time.Duration {
	end := start.Add(deadline)
	if e := expiry.Add(-StopGrace); e.Before(end) {
		end = e
	}
	return end.Sub(start)
}

// EphemeralGiB is the task's ephemeral storage override: 0 (the 20 GiB
// default) when the source plus 8 GiB fits in 20 GiB, else that figure
// rounded up to a whole GiB, at most 200.
func EphemeralGiB(sourceBytes int64) int {
	if sourceBytes < 0 {
		sourceBytes = 0
	}
	const gib = int64(1) << 30
	n := (sourceBytes + ScratchHeadroom + gib - 1) / gib
	if n <= ScratchFloorGiB {
		return 0
	}
	if n > 200 {
		return 200
	}
	return int(n)
}

// Job error codes: every media.job.* row of the copy deck, plus retired.
const (
	CodeUnsupportedContainer  = "unsupported_container"
	CodeNoVideo               = "no_video"
	CodeNoAudio               = "no_audio"
	CodeUnsupportedVideoCodec = "unsupported_video_codec"
	CodeUnsupportedAudioCodec = "unsupported_audio_codec"
	CodeSourceDimensions      = "source_dimensions"
	CodeSourceFrameRate       = "source_frame_rate"
	CodeSourceTooLong         = "source_too_long"
	CodeNeedsLongClass        = "needs_long_class"
	CodeAllowanceExceeded     = "allowance_exceeded"
	CodeUnreadable            = "unreadable"
	CodeOutputTooLarge        = "output_too_large"
	CodeUnsupportedHDR        = "unsupported_hdr"
	CodeSourceChanged         = "source_changed"
	CodeSourceUnreadable      = "source_unreadable"
	CodeSourceNotFound        = "source_not_found"
	CodeSourceTooLarge        = "source_too_large"
	CodeGrantExpired          = "grant_expired"
	CodeDeadlineExceeded      = "deadline_exceeded"
	CodeEngineFailed          = "engine_failed"
	CodeEngineUnavailable     = "engine_unavailable"
	CodeEngineLost            = "engine_lost"
	CodeStoreChanged          = "store_changed"
	CodeStoreWritesDenied     = "store_writes_denied"
	CodeRetired               = "retired"
)

// HandlerCodes are the codes a result object may carry: every job code
// except the ones only the console decides (grant_expired,
// deadline_exceeded, engine_unavailable, engine_lost, retired,
// store_changed, store_writes_denied).
var HandlerCodes = map[string]bool{
	CodeUnsupportedContainer:  true,
	CodeNoVideo:               true,
	CodeNoAudio:               true,
	CodeUnsupportedVideoCodec: true,
	CodeUnsupportedAudioCodec: true,
	CodeSourceDimensions:      true,
	CodeSourceFrameRate:       true,
	CodeSourceTooLong:         true,
	CodeNeedsLongClass:        true,
	CodeAllowanceExceeded:     true,
	CodeUnreadable:            true,
	CodeOutputTooLarge:        true,
	CodeUnsupportedHDR:        true,
	CodeSourceChanged:         true,
	CodeSourceUnreadable:      true,
	CodeSourceNotFound:        true,
	CodeSourceTooLarge:        true,
	CodeEngineFailed:          true,
}

// Exit codes of the two containers, the container names, and the
// environment variables the console sets on them (spec §5.5).
const (
	ExitDone         = 0
	ExitFailed       = 1
	ExitGrantExpired = 75

	DeadlineExitReached  = 0
	DeadlineExitBadInput = 3
	DeadlineExitStopped  = 143

	ContainerCodec    = "codec"
	ContainerDeadline = "deadline"

	PayloadEnv  = "CARLOS_MEDIA_JOB"
	ProgressEnv = "CARLOS_MEDIA_PROGRESS" // progress.go
	DeadlineEnv = "CARLOS_MEDIA_DEADLINE_S"
	ExpiryEnv   = "CARLOS_MEDIA_GRANT_EXPIRY"
)

// ClassifyStop names a failed stop (spec §5.3 "stopped, failure"): the
// result object's error when it is a handler code; else grant_expired when
// codec exited 75; else deadline_exceeded when the deadline container
// exited on reaching its deadline; else engine_failed.
func ClassifyStop(resultErr string, codecExit, deadlineExit *int) string {
	switch {
	case HandlerCodes[resultErr]:
		return resultErr
	case codecExit != nil && *codecExit == ExitGrantExpired:
		return CodeGrantExpired
	case deadlineExit != nil && *deadlineExit == DeadlineExitReached:
		return CodeDeadlineExceeded
	}
	return CodeEngineFailed
}
