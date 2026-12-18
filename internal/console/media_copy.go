package console

import (
	"fmt"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediajobs"
)

// mediaCopy is the approved media conversion copy deck
// (docs/superpowers/notes/media-conversion-copy-deck.md, approved
// 2026-11-17): the door's refusals, the store check phrases and the job
// error messages, by deck key. Apply later edits through copy review, not by
// hand. The plan cap's sentence is cli.cap.media_minutes in capCopy.
var mediaCopy = map[string]string{
	// Door refusals (JSON {"error", "code"}).
	"media.claims_console":       "media conversion and browser uploads are not available on this console while it runs in host-claim mode. ask this deployment's operator",
	"media.not_configured":       "media conversion is not set up on this deployment. ask this deployment's operator",
	"media.bad_key":              `name the source object, as in {"key": "uploads/a1b2.mov"}. a key is at most 512 bytes, has no control characters and no "." or ".." segment, and is not under derived/`,
	"media.unknown_preset":       "preset is video-720p or audio-aac",
	"media.unknown_class":        "class is short or long",
	"media.no_store":             "%s has no object store yet. create one with carlos store create --app %s",
	"media.store_unverified":     "this store cannot be used for conversion or browser uploads: %s. ask this deployment's operator to fix that, then try again",
	"media.no_engine_in_region":  "conversion runs in %s, but this store is in %s. ask this deployment's operator",
	"media.store_region":         "browser uploads and conversion are not supported yet for a store in another region. this store is in %s",
	"media.store_writes_denied":  "this store refuses new objects because the account is past its storage allowance. delete objects or add storage, then try again",
	"media.source_not_found":     "there is no object at that key",
	"media.source_unreadable":    "that object cannot be read for conversion. a scan may have found it infected",
	"media.source_empty":         "that object is empty",
	"media.source_too_large":     "that object is %s. %s converts sources up to %s",
	"media.engine_misconfigured": "the conversion engine failed its safety checks, so this conversion does not start. ask this deployment's operator",
	"media.busy_account":         "this account already has %d conversions waiting or running. wait for one to finish",
	"media.queue_full":           "the conversion queue is full. try again in a minute",
	"media.rate":                 "this account has asked for more than %d conversions in a minute. try again in a moment",
	"media.job_not_found":        "this app has no conversion with that id",

	// Browser uploads (carlos store uploads, JSON). The host-claim refusal
	// is media.claims_console; no_store and store_unverified are the
	// door's.
	"uploads.not_configured":   "browser uploads are not set up on this deployment",
	"uploads.bad_origin":       "%q is not an origin uploads accept. use https:// and a host, or http://localhost:<port>",
	"uploads.too_many_origins": "uploads accept at most 8 origins",
	"uploads.no_hosts":         "this app has no ready platform hostname yet. name the origins with --origin",
	// Audit rows (Luna pass 3): enable's origins, comma separated.
	"audit.uploads_enable":  "enabled browser uploads from %s (cli)",
	"audit.uploads_disable": "disabled browser uploads (cli)",

	// Store checks: one fills media.store_unverified.
	"media.check.name":       "its bucket is not named the way this deployment names buckets",
	"media.check.owner":      "its bucket belongs to another AWS account",
	"media.check.region":     "its bucket is in another region",
	"media.check.encryption": "its bucket does not use SSE-S3 encryption, which conversion needs",
	"media.check.versioning": "its bucket is versioned",
	"media.check.policy":     "its bucket has a bucket policy this platform did not write",
	"media.check.lifecycle":  "its bucket has a lifecycle rule this platform did not write",
	"media.check.cors":       "its bucket has a CORS rule this platform did not write",

	// Job errors: a failed job's error.message. The deck's "door copy" rows
	// are mediaJobAliases, not repeated here.
	"media.job.unsupported_container":   "the file is not a format conversion can read: MP4, MOV, 3GP, WebM or MKV; for audio, it also reads MP3, WAV, FLAC and Ogg",
	"media.job.no_video":                "the file has no video track. convert it with the audio-aac preset",
	"media.job.no_audio":                "the file has no audio track",
	"media.job.unsupported_video_codec": "the video codec is not one conversion can read: H.264, HEVC, VP8, VP9 or AV1",
	"media.job.unsupported_audio_codec": "the audio codec is not one conversion can read: AAC, Opus, Vorbis, MP3, FLAC or PCM",
	"media.job.source_dimensions":       "the video is larger than %s",
	"media.job.source_frame_rate":       "the video has more than %d frames a second",
	"media.job.source_too_long":         "the file is longer than %s, the maximum for this preset",
	"media.job.source_too_long_hdr":     "the HDR video is longer than %s, the maximum for HDR video up to 1080p",
	"media.job.needs_long_class":        "the file is longer than %s, the most the short class converts. submit it again in the long class",
	"media.job.needs_long_class_hi":     `the video is above 1080p, which only the long class converts. submit the same request again with "class": "long"`,
	"media.job.allowance_exceeded":      "this account's media allowance for the month does not cover this file. buy a media pack or move to a larger plan to convert it",
	"media.job.unreadable":              "the file could not be read. it may be damaged or cut short",
	"media.job.output_too_large":        "a converted file would be over 5 GB, the maximum for one output",
	"media.job.unsupported_hdr":         "this kind of HDR video cannot be converted yet",
	"media.job.source_changed":          "the object changed after it was submitted. submit it again",
	"media.job.grant_expired":           "the conversion ran past its one-hour window",
	"media.job.deadline_exceeded":       "the conversion took longer than its time limit and was stopped",
	"media.job.engine_failed":           "the conversion engine failed on this file. ask this deployment's operator",
	"media.job.engine_unavailable":      "the conversion engine could not start. upload the file under a new key to try again",
	"media.job.engine_lost":             "the conversion engine lost track of this job. upload the file under a new key to try again",
	"media.job.store_changed":           "the store was replaced while this job waited. submit it again",

	// Store teardown (browser): a store destroy, an app purge or a seed
	// finish while a conversion is still stopping (the app's name), and
	// account deletion (pre-flight F23).
	"media.retire_pending":         "Conversions for “%s” are still stopping. Try again in a minute.",
	"media.retire_pending_account": "This account’s conversions are still stopping. Try again in a minute.",

	// Operator surfaces: the pass worker's name on the operator pages'
	// job list, and system media status's refusal for a person on
	// neither operator list (403).
	"jobs.label.media_pass":  "Media conversion",
	"system_media.forbidden": "media status needs a deployment operator (CARLOS_SYSTEM_OPERATORS or CARLOS_STORE_OPERATORS)",
}

// mediaJobAliases are the deck's "door copy" job rows: a failed job's
// message for these codes is the door's message for the same code (plan 2
// pre-flight F5).
var mediaJobAliases = map[string]string{
	"media.job.source_unreadable":   "media.source_unreadable",
	"media.job.source_not_found":    "media.source_not_found",
	"media.job.source_too_large":    "media.source_too_large",
	"media.job.store_writes_denied": "media.store_writes_denied",
}

// mediaText is the deck's message for key, filled with args. A door-copy
// job key reads its door row.
func mediaText(key string, args ...any) string {
	if door, ok := mediaJobAliases[key]; ok {
		key = door
	}
	return fmt.Sprintf(mediaCopy[key], args...)
}

// mediaDuration writes a limit as the deck's job messages do: "2 hours",
// "1 hour", "30 minutes", "1 minute"; a figure that is not whole minutes in
// seconds.
func mediaDuration(d time.Duration) string {
	unit := func(n int64, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.FormatInt(n, 10) + " " + many
	}
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return unit(int64(d/time.Hour), "hour", "hours")
	case d >= time.Minute && d%time.Minute == 0:
		return unit(int64(d/time.Minute), "minute", "minutes")
	}
	return unit(int64(d/time.Second), "second", "seconds")
}

// mediaJobMessage is a failed job's error.message: always the deck's row
// for its code, filled from the row and the deployment's limits, never
// from the result object's text (spec §5.3). A code the deck has no row
// for (only retired, which no answer shows) reads as engine_failed.
func mediaJobMessage(j mediajobs.Job, l media.Limits) string {
	key := "media.job." + j.ErrorCode
	if _, ok := mediaCopy[key]; !ok {
		if _, ok := mediaJobAliases[key]; !ok {
			key = "media.job." + media.CodeEngineFailed
		}
	}
	switch j.ErrorCode {
	case media.CodeSourceDimensions:
		return mediaText(key, media.MaxDimensions)
	case media.CodeSourceFrameRate:
		return mediaText(key, media.MaxFPS)
	case media.CodeSourceTooLong:
		w, h, hdr := 0, 0, false
		if s := jobSource(j); s != nil {
			w, h, hdr = s.Width, s.Height, s.HDR
		}
		if j.Preset == media.PresetVideo720p && hdr && !media.Above1080p(w, h) {
			// HDR up to 1080p has its own maximum (spec §11 A7).
			key = "media.job.source_too_long_hdr"
		}
		return mediaText(key, mediaDuration(l.MaxDuration(j.Preset, w, h, hdr)))
	case media.CodeNeedsLongClass:
		// The short video class refuses a source above 1080p whatever
		// its length (spec §11 A7); the result's facts say which.
		if s := jobSource(j); j.Preset == media.PresetVideo720p && s != nil && media.Above1080p(s.Width, s.Height) {
			return mediaText("media.job.needs_long_class_hi")
		}
		return mediaText(key, mediaDuration(l.Granted(media.ClassKey{Preset: j.Preset, Class: media.ClassShort})))
	case media.CodeSourceTooLarge:
		return mediaText(key, billingBytes(j.Bytes), j.Preset, billingBytes(l.MaxBytes(j.Preset)))
	}
	return mediaText(key)
}

// jobSource is the source facts a job's stored result carries: the
// probe's, on a done job or a failure the probe refused; nil when there
// are none.
func jobSource(j mediajobs.Job) *media.SourceFacts {
	if j.Result == nil {
		return nil
	}
	return j.Result.Source
}
