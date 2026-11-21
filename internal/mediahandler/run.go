package mediahandler

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// exitStopped is the codec's exit when it is stopped (SIGTERM, which
// ECS sends when the deadline container or the console ends the task,
// or its context ending) before it finished: 128 + SIGTERM, what a
// process SIGTERM killed reports. No result is written: the console
// classifies the stop from the deadline container's exit
// (media.ClassifyStop).
const exitStopped = 143

// Run is the codec's whole program: payload is media.PayloadEnv's value.
// It answers the process's exit code. The flow (spec §6):
//
//	download → sniff → probe → check → (audio-aac: measure, the gain)
//	→ encode (video-720p: video, poster; audio-aac: audio under the
//	ceiling) → readFMP4 + the playlist → (audio-aac: peaks) → ffmpeg's
//	version → every child dead → collect → upload the three outputs in
//	order → the result object → exit 0.
//
// Exits (finish):
//
//   - 0 once the result object is written;
//   - SIGTERM, or ctx ending: every child killed (runChild), exit
//     exitStopped, no result;
//   - errGrantExpired (a transfer not begun because the grant's expiry
//     has come, a 403 within a minute of it, or an ffmpeg pass still
//     running at it): exit media.ExitGrantExpired, no result (the result
//     PUT has expired with the same grant). The same when it is the
//     failure result's own PUT that meets the expiry;
//   - a jobError anywhere (a refused payload aside), a 403 well before
//     the expiry included (put's storeDenied): a best-effort result
//     object with its code, exit media.ExitFailed;
//   - the success result not written for any other reason (a 412, a
//     store that kept breaking): exit media.ExitFailed, no second
//     attempt, since that result may be stored already.
//
// Every ffmpeg and ffprobe pass runs under the grant's deadline
// (grantContext): converting past it cannot be uploaded. The download
// and the uploads do not: a transfer begun before the expiry completes
// (spec §5.4), and each checks the expiry before it begins.
func Run(ctx context.Context, cfg Config, payload string) int {
	cfg = cfg.withDefaults()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stop()
	p, err := parsePayload(payload)
	if err != nil {
		// engine.codec.payload_refused (approved, Luna pass 5). The reason
		// is one of parsePayload's fixed strings, never a value from the
		// payload.
		cfg.Logf("codec: payload refused: %v", err)
		return media.ExitFailed
	}
	return finish(ctx, cfg, p, runJob(ctx, cfg, p))
}

// runJob is Run's flow from the scratch to the result object.
func runJob(ctx context.Context, cfg Config, p media.Payload) error {
	if err := prepareScratch(cfg.Scratch); err != nil {
		// engine.codec.scratch (approved, Luna pass 5).
		cfg.Logf("codec: scratch directory unusable: %v", err)
		return jobError{media.CodeEngineFailed}
	}
	if err := download(ctx, cfg, p, sourcePath(cfg)); err != nil {
		return err
	}
	gctx, cancel := grantContext(ctx, cfg, p)
	defer cancel()
	f, probed, durationMS, version, err := convert(gctx, cfg, p)
	// Once the probe has read the source, a failure's result carries what
	// it read (branch review round 1, P2-3).
	withFacts := func(err error) error {
		if !probed {
			return err
		}
		return probedError{err: err, facts: errorFacts(f, p.Preset)}
	}
	if err != nil {
		return withFacts(grantEnded(ctx, gctx, err))
	}
	if err := childrenDead(cfg); err != nil {
		return withFacts(err)
	}
	outputs, err := deliver(ctx, cfg, p, f)
	if err != nil {
		return withFacts(err)
	}
	r := media.Result{
		V:         media.ResultVersion,
		Execution: p.Execution,
		Source:    sourceFacts(f, p.Preset, durationMS),
		FFmpeg:    version,
		Outputs:   outputs,
	}
	if err := writeResult(ctx, cfg, p, r); err != nil {
		var denied storeDenied
		if errors.As(err, &denied) {
			return withFacts(err) // nothing was stored: finish writes the failure result
		}
		return resultUnwritten{err}
	}
	return nil
}

// grantContext is ctx ended at the grant's expiry. The expiry is read
// against cfg.Now (the clock every transfer compares it with), and the
// time left is put on Go's own clock, which a context's deadline uses.
func grantContext(ctx context.Context, cfg Config, p media.Payload) (context.Context, context.CancelFunc) {
	left := time.Unix(p.Expiry, 0).Sub(cfg.Now())
	return context.WithTimeout(ctx, left)
}

// grantEnded maps an error of a pass run under gctx: gctx's end while
// ctx goes on is the grant's expiry; anything else is as it is.
func grantEnded(ctx, gctx context.Context, err error) error {
	if ctx.Err() == nil && gctx.Err() != nil && errors.Is(err, gctx.Err()) {
		return errGrantExpired
	}
	return err
}

// convert sniffs, probes and checks the source, encodes it, packages
// the media file and makes the preset's third output, and reads ffmpeg's
// version, all under ctx (the grant's). durationMS is what was
// converted: readFMP4's, never more than the granted duration
// (packageOutput, spec A2).
func convert(ctx context.Context, cfg Config, p media.Payload) (f probeFacts, probed bool, durationMS int64, version string, err error) {
	demuxer, f, probed, err := inspectSource(ctx, cfg, p)
	if err != nil {
		return f, probed, 0, "", err
	}
	switch p.Preset {
	case media.PresetVideo720p:
		durationMS, err = convertVideo(ctx, cfg, p, demuxer, f)
	case media.PresetAudioAAC:
		durationMS, err = convertAudio(ctx, cfg, p, demuxer, f)
	default:
		err = jobError{media.CodeEngineFailed} // Validate knows only these two
	}
	if err != nil {
		return f, true, 0, "", err
	}
	version, err = ffmpegVersion(ctx, cfg)
	return f, true, durationMS, version, err
}

// convertVideo is video-720p's: the video and the poster
// (encodeVideo), the poster required (a run that exits 0 with no file
// decoded no frame: unreadable), then video.mp4's playlist.
func convertVideo(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts) (int64, error) {
	if err := encodeVideo(ctx, cfg, p, demuxer, f); err != nil {
		return 0, err
	}
	if _, err := os.Lstat(outPath(cfg, videoNames[2])); errors.Is(err, fs.ErrNotExist) {
		// engine.encode.no_frame (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg wrote no frame to %s", videoNames[2])
		return 0, jobError{media.CodeUnreadable}
	}
	return packageOutput(cfg, p, videoNames[0], videoNames[1])
}

// convertAudio is audio-aac's, in the order Task 5 left: the loudness
// pass, the encode under the ceiling, audio.mp4's playlist, then the
// peaks with the gain audio.mp4 was finally encoded with, over the
// converted duration.
func convertAudio(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts) (int64, error) {
	gain, err := measureLoudness(ctx, cfg, p, demuxer, f)
	if err != nil {
		return 0, err
	}
	final, err := encodeAudioUnderCeiling(ctx, cfg, p, demuxer, f, gain)
	if err != nil {
		return 0, err
	}
	durationMS, err := packageOutput(cfg, p, audioNames[0], audioNames[1])
	if err != nil {
		return 0, err
	}
	durationMS = min(durationMS, p.Limits.GrantedMS)
	if err := makePeaks(ctx, cfg, p, demuxer, f, final, durationMS); err != nil {
		return 0, err
	}
	return durationMS, nil
}

// errorFacts are a failure result's source facts once the probe has
// read the source: sourceFacts with the probe's own duration, less any
// fact the result's schema refuses (a dimension outside 1 to
// media.MaxSide, a codec the check refuses), which the job's code has
// already named.
func errorFacts(f probeFacts, preset string) *media.SourceFacts {
	s := sourceFacts(f, preset, max(f.DurationMS, 0))
	if s.Width < 1 || s.Width > media.MaxSide || s.Height < 1 || s.Height > media.MaxSide {
		s.Width, s.Height = 0, 0
	}
	if !videoCodecs[s.VideoCodec] {
		s.VideoCodec = ""
	}
	if !audioCodecs[s.AudioCodec] {
		s.AudioCodec = ""
	}
	return s
}

// probedError is a job's error after the probe read its source: finish
// writes facts into the failure result.
type probedError struct {
	err   error
	facts *media.SourceFacts
}

func (e probedError) Error() string { return e.err.Error() }

func (e probedError) Unwrap() error { return e.err }

// failureResult is the result object of a job that failed with code:
// facts when the probe read the source, else none.
func failureResult(execution, code string, facts *media.SourceFacts) media.Result {
	return media.Result{V: media.ResultVersion, Execution: execution, Error: code, Source: facts}
}

// sourceFacts are the result's source facts: the converted duration
// (spec A2: what the job is charged for, at most the grant), the
// source's stored dimensions, video codec and whether it is HDR
// (video-720p), and its audio codec when it has audio.
func sourceFacts(f probeFacts, preset string, durationMS int64) *media.SourceFacts {
	s := &media.SourceFacts{DurationMS: durationMS}
	if preset == media.PresetVideo720p && f.VideoIndex >= 0 {
		s.Width, s.Height, s.VideoCodec, s.HDR = f.Width, f.Height, f.VideoCodec, f.HDR
	}
	if f.AudioIndex >= 0 {
		s.AudioCodec = f.AudioCodec
	}
	return s
}

// deliver collects the preset's three outputs from <scratch>/out and
// uploads them in payload order, each from its open file. A refusal by
// collect uploads nothing. video.mp4 and poster.jpg carry the output
// size (outputSize, preflight F16).
func deliver(ctx context.Context, cfg Config, p media.Payload, f probeFacts) ([]media.OutputFact, error) {
	names := media.OutputNames(p.Preset)
	cs, err := collect(filepath.Join(cfg.Scratch, "out"), names, outputBounds(p))
	if err != nil {
		// engine.collect.refused (approved, Luna pass 5). err is an
		// outputRefused: an output's name and a fixed reason.
		cfg.Logf("codec: %v", err)
		return nil, err
	}
	defer closeCollected(cs)
	w, h := outputSize(f)
	var outs []media.OutputFact
	for i, c := range cs {
		etag, err := upload(ctx, cfg, p, p.Transfers.Outputs[i], c)
		if err != nil {
			return nil, err
		}
		o := media.OutputFact{Name: c.Name, Bytes: c.Size, ETag: etag, ContentType: media.ContentType(c.Name)}
		if c.Name == "video.mp4" || c.Name == "poster.jpg" {
			o.Width, o.Height = w, h
		}
		outs = append(outs, o)
	}
	return outs, nil
}

// resultUnwritten is the success result's PUT failing: the job ends
// without a second attempt (finish).
type resultUnwritten struct{ err error }

func (e resultUnwritten) Error() string { return "result not written: " + e.err.Error() }

func (e resultUnwritten) Unwrap() error { return e.err }

// finish logs err's outcome, writes the failure's result object when
// there is one to write, and answers the exit code (see Run).
func finish(ctx context.Context, cfg Config, p media.Payload, err error) int {
	var je jobError
	var unwritten resultUnwritten
	switch {
	case err == nil:
		// engine.codec.done (approved, Luna pass 5).
		cfg.Logf("codec: done; outputs and result written")
		return media.ExitDone
	case ctx.Err() != nil:
		// engine.codec.stopped (approved, Luna pass 5). Go's context error.
		cfg.Logf("codec: stopped: %v", ctx.Err())
		return exitStopped
	case errors.Is(err, errGrantExpired):
		// engine.codec.grant_expired (approved, Luna pass 5).
		cfg.Logf("codec: the grant has expired; no result is written")
		return media.ExitGrantExpired
	case errors.As(err, &unwritten):
		// engine.codec.result_unwritten (approved, Luna pass 5). Why is
		// logged where the PUT failed.
		cfg.Logf("codec: converted, but the result could not be written")
		return media.ExitFailed
	case !errors.As(err, &je):
		// engine.codec.unexpected (approved, Luna pass 5). The type alone:
		// an error's text could quote a URL (preflight F6).
		cfg.Logf("codec: an unexpected %T ends the job", err)
		je = jobError{media.CodeEngineFailed}
	}
	var probed probedError
	var facts *media.SourceFacts
	if errors.As(err, &probed) {
		facts = probed.facts
	}
	// engine.codec.failed (approved, Luna pass 5).
	cfg.Logf("codec: failed: %s", je.code)
	werr := writeResult(ctx, cfg, p, failureResult(p.Execution, je.code, facts))
	switch {
	case werr == nil:
	case ctx.Err() != nil:
		cfg.Logf("codec: stopped: %v", ctx.Err())
		return exitStopped
	case errors.Is(werr, errGrantExpired):
		// The failure result itself met the grant's expiry: the console
		// reads exit 75 as grant_expired (Task 6 fix 1, Astra P2).
		cfg.Logf("codec: the grant has expired; no result is written")
		return media.ExitGrantExpired
	default:
		// engine.codec.error_unwritten (approved, Luna pass 5).
		cfg.Logf("codec: the result naming %s could not be written", je.code)
	}
	return media.ExitFailed
}
