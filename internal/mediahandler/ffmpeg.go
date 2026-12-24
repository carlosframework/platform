package mediahandler

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/carlosframework/platform/internal/media"
)

// The encoder settings. x264Preset is the slowest preset that runs at
// least 3 times real time on long-class 1080p (plan 1 Task 5 Step 2):
// the spike measured veryfast 10.35, faster 5.65 and medium 5.85 times
// real time there, so medium (spike report, "Values for plans 2 and 3";
// spec §11 A7). x264CRF is the spike's unchanged 23.
const (
	x264Preset = "medium"
	x264CRF    = 23
)

// The muxer settings: one fragmented MP4 with 4 s fragments, its
// header first (empty_moov), each fragment's offsets relative to its
// own moof (default_base_moof), and no mfra trailer (skip_trailer), so
// the file is ftyp, moov, then moof/mdat pairs, which is what readFMP4
// accepts. With no edit list in a fragmented file, the muxer delays
// every track by the video's B-frame decoder delay (two frames with
// these x264 settings), so the file runs that much past its content;
// negative_cts_offsets would avoid it, but on Debian's 7.1.5 it does so
// only for some inputs (a 10 fps source, or 1 s of video under 9 s of
// audio, still starts the video two frames late) and then shifts the
// video alone, putting the audio two frames ahead of it (plan 3 Task 4
// fix 1). Video cuts a fragment at the first keyframe at least 4 s on
// (keyframes come every 2 s); audio has no keyframe to wait for, so
// the fragment duration itself is the trigger. TestMuxerArgsMatchTheFixtures
// holds these to the arguments that made testdata/fmp4.
const (
	videoMovflags  = "+frag_keyframe+empty_moov+default_base_moof+skip_trailer"
	audioMovflags  = "+empty_moov+default_base_moof+skip_trailer"
	fragmentMicros = "4000000"
)

// sdrFilter scales to the output size with square pixels; hdrFilter
// does the same, then tone-maps PQ or HLG to BT.709 SDR (spike: the
// chain and operator plan 1 confirms). %d:%d is the output size.
// padFilter ends the video encode's chain when the job has audio: the
// last frame is repeated, then the video cut at %s, the probed
// duration, as an absolute time (trim=end), so a video that starts late
// is not run on past it. padAudio first fills the audio's timeline
// with silence, from 0 and over any gap (aresample async, first_pts),
// so its samples count time, then pads it with silence to the probed
// duration, and never cuts it. Both tracks then last as long as the
// source (fix rounds 1 and 2).
const (
	sdrFilter = "scale=%d:%d:flags=bicubic,setsar=1,format=yuv420p"
	hdrFilter = "scale=%d:%d:flags=bicubic,setsar=1,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709," +
		"tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p"
	padFilter = ",tpad=stop_mode=clone:stop=-1,trim=end=%s"
	padAudio  = "aresample=async=1:first_pts=0,apad=whole_dur=%s"
)

// The outputs' names, in media.OutputNames order.
var (
	videoNames = media.OutputNames(media.PresetVideo720p) // video.mp4, video.m3u8, poster.jpg
	audioNames = media.OutputNames(media.PresetAudioAAC)  // audio.mp4, audio.m3u8, peaks.json
)

// outPath is <scratch>/out/<name>.
func outPath(cfg Config, name string) string { return filepath.Join(cfg.Scratch, "out", name) }

// msSeconds formats milliseconds as seconds with three decimals, as
// ffmpeg's -t and -ss take them: 90500 is "90.500". A negative value is
// "0.000".
func msSeconds(ms int64) string {
	ms = max(ms, 0)
	return fmt.Sprintf("%d.%03d", ms/1000, ms%1000)
}

// stripArgs follow the maps of every encode: no subtitle or data
// stream, none of the source's metadata or chapters (its location
// included, spec §5.1), and at most the granted duration.
func stripArgs(p media.Payload) []string {
	return []string{"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", msSeconds(p.Limits.GrantedMS)}
}

// displayWidth is the source's width with its sample aspect ratio
// applied, rounded to the nearest pixel: what a player shows, which
// ffmpeg's convention keeps the height of.
func displayWidth(f probeFacts) int {
	if f.SARNum <= 0 || f.SARDen <= 0 || f.SARNum == f.SARDen {
		return f.Width
	}
	return int((int64(f.Width)*int64(f.SARNum) + int64(f.SARDen)/2) / int64(f.SARDen))
}

// outputSize is the video's and the poster's size: targetSize of the
// source's display size (preflight F16 fills OutputFact from it).
func outputSize(f probeFacts) (w, h int) {
	return targetSize(displayWidth(f), f.Height, f.Rotation)
}

// videoFilter is the -vf of the poster, and of the video encode without
// the pad: the scale to outputSize with square pixels, with the tone
// map for an HDR source.
func videoFilter(f probeFacts) string {
	w, h := outputSize(f)
	if f.HDR {
		return fmt.Sprintf(hdrFilter, w, h)
	}
	return fmt.Sprintf(sdrFilter, w, h)
}

// videoArgs are video-720p's encode: the chosen video stream (and audio
// stream, when there is one) of the source, at most the granted
// duration, to H.264 High at most 1280x720 and 30 fps with a keyframe
// every 2 s, and AAC-LC stereo 48 kHz 128 kbit/s or no audio, in
// <scratch>/out/video.mp4 (spec §5.1). The order is plan 3 Task 4's.
//
// With audio, both streams last exactly the probed duration, which is
// the longer of the source's streams (its header's, or the longest
// taken stream's; plan 3 Task 4 fix 1): the video's last frame is
// repeated (tpad) and cut there (trim=end), and the audio is filled
// with silence from 0 and over gaps (aresample async) and padded to it
// (apad whole_dur), never cut. Both measure from the source's start,
// not their own stream's, so a stream that starts late or an audio gap
// is not counted twice (fix 2: as trim=duration and a bare apad did, a
// video starting at 2 s under 5 s of audio ran to 7 s). Audio longer than that
// (a Matroska with no header duration, where the probe timed the
// video's packets) is kept whole, past the video's end, and readFMP4
// counts it; an atrim would drop it. So a short video under long audio
// does not end the video track early, which would leave the rest of
// the audio in one last fragment past the playlist's timeline, and a
// video longer than its audio is not cut to the audio. -shortest is not
// used: on Debian's 7.1.5, with an endless tpad, it cut a 6 s video
// with 2 s of audio at 5 s, or ran it to 15 s or 50 s, as unrelated
// options changed, and let the audio run 0.2 s past the video. -t
// caps everything at the grant.
func videoArgs(cfg Config, f probeFacts, p media.Payload, demuxer string) []string {
	args := ffmpegInputArgs(cfg, demuxer)
	args = append(args, "-map", "0:"+strconv.Itoa(f.VideoIndex))
	if f.AudioIndex >= 0 {
		args = append(args, "-map", "0:"+strconv.Itoa(f.AudioIndex))
	}
	args = append(args, stripArgs(p)...)
	vf := videoFilter(f)
	length := msSeconds(f.DurationMS)
	if f.AudioIndex >= 0 {
		vf += fmt.Sprintf(padFilter, length)
	}
	args = append(args, "-vf", vf,
		"-c:v", "libx264", "-profile:v", "high", "-preset", x264Preset, "-crf", strconv.Itoa(x264CRF),
		"-maxrate", "2500k", "-bufsize", "5000k", "-pix_fmt", "yuv420p", "-fpsmax", "30",
		"-force_key_frames", "expr:gte(t,n_forced*2)", "-sc_threshold", "0")
	if f.AudioIndex >= 0 {
		args = append(args, "-c:a", "aac", "-b:a", "128k", "-ac", "2", "-ar", "48000",
			"-af", fmt.Sprintf(padAudio, length))
	} else {
		args = append(args, "-an")
	}
	return append(args, "-f", "mp4", "-movflags", videoMovflags, "-min_frag_duration", fragmentMicros,
		outPath(cfg, videoNames[0]))
}

// posterTime is where the poster is taken, in milliseconds: 1 s in, or
// the midpoint of a source shorter than 2 s (spec §5.1).
func posterTime(durationMS int64) int64 {
	if durationMS < 2000 {
		return max(durationMS, 0) / 2
	}
	return 1000
}

// posterArgs are the poster's: the video stream alone, sought to
// posterTime before the input (-ss is an input option there), through
// the video encode's filter, one JPEG frame at
// <scratch>/out/poster.jpg. The muxer is named (image2, one image), as
// every output's is, rather than guessed from the file name.
func posterArgs(cfg Config, f probeFacts, p media.Payload, demuxer string) []string {
	in := ffmpegInputArgs(cfg, demuxer)
	// -ss goes just before -i, after the other input options.
	args := append([]string{}, in[:len(in)-2]...)
	args = append(args, "-ss", msSeconds(posterTime(f.DurationMS)))
	args = append(args, in[len(in)-2:]...)
	args = append(args, "-map", "0:"+strconv.Itoa(f.VideoIndex), "-an")
	args = append(args, stripArgs(p)...)
	return append(args, "-vf", videoFilter(f), "-frames:v", "1", "-q:v", "3",
		"-f", "image2", "-update", "1", outPath(cfg, videoNames[2]))
}

// audioArgs are audio-aac's encode: the chosen audio stream, at most
// the granted duration, at 48 kHz, mono for a mono source and stereo
// otherwise (more channels mixed down in planar float, as the loudness
// pass mixes them: measureFormat), with the one linear gain
// gainDB (plan 3 Task 5; a gain that is not a finite number is none),
// to AAC-LC at 64 or 128 kbit/s in <scratch>/out/audio.mp4 (spec §5.1).
func audioArgs(cfg Config, f probeFacts, p media.Payload, demuxer string, gainDB float64) []string {
	layout, rate := audioLayout(f)
	args := ffmpegInputArgs(cfg, demuxer)
	args = append(args, "-map", "0:"+strconv.Itoa(f.AudioIndex), "-vn")
	args = append(args, stripArgs(p)...)
	return append(args,
		"-af", "aformat=channel_layouts="+layout+measureFormat+","+volumeFilter(gainDB),
		"-c:a", "aac", "-b:a", rate,
		"-f", "mp4", "-movflags", audioMovflags, "-frag_duration", fragmentMicros,
		outPath(cfg, audioNames[0]))
}

// audioLayout is audio-aac's output layout and bitrate: mono at 64k for
// a mono source, else stereo at 128k. Any other channel count, 0 (which
// ffprobe answers when it cannot tell) included, is stereo: the count
// is only compared, never divided by, and ffmpeg's decoder, not the
// probe, decides whether the stream decodes. The loudness pass measures
// the same layout the encode writes (measureArgs).
func audioLayout(f probeFacts) (layout, bitrate string) {
	if f.Channels == 1 {
		return "mono", "64k"
	}
	return "stereo", "128k"
}

// volumeFilter is the one linear gain, in dB with two decimals; a gain
// that is not a finite number is none.
func volumeFilter(gainDB float64) string {
	if math.IsNaN(gainDB) || math.IsInf(gainDB, 0) {
		gainDB = 0
	}
	return "volume=" + strconv.FormatFloat(gainDB, 'f', 2, 64) + "dB"
}

// encodeVideo runs video-720p's two encodes through runChild: the
// video, then the poster. A poster sought past the end of the video
// stream (a header duration longer than the video's) finds no frame:
// Debian's ffmpeg 7.1.5 then fails to open the JPEG encoder and exits
// 1 (another build may exit 0 having written nothing). Either way,
// when the poster was sought past 0, it is taken again from the first
// frame, and only that run's failure fails the job.
func encodeVideo(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts) error {
	if err := encodeReporting(ctx, cfg, p, f, videoArgs(cfg, f, p, demuxer)); err != nil {
		return err
	}
	poster := outPath(cfg, videoNames[2])
	err := encode(ctx, cfg, "poster", posterArgs(cfg, f, p, demuxer))
	var je jobError
	switch {
	case posterTime(f.DurationMS) == 0:
		return err
	case err == nil:
		if _, serr := os.Lstat(poster); !errors.Is(serr, fs.ErrNotExist) {
			return nil // collect checks what is there
		}
	case !errors.As(err, &je) || je.code != media.CodeUnreadable:
		return err // a stopping task, or the engine's failure
	}
	if err := os.Remove(poster); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return packageFailed(cfg, videoNames[2], err)
	}
	first := f
	first.DurationMS = 0 // posterTime 0
	return encode(ctx, cfg, "poster from the first frame", posterArgs(cfg, first, p, demuxer))
}

// encodeAudio runs audio-aac's encode through runChild.
func encodeAudio(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts, gainDB float64) error {
	return encode(ctx, cfg, "audio", audioArgs(cfg, f, p, demuxer, gainDB))
}

// encodeLogTail is how much of a failed encode's stderr reaches the log.
const encodeLogTail = 4 << 10

// encode runs one ffmpeg encode (what names it in the log) in
// <scratch>/tmp and maps its outcome with ffmpegOutcome, logging the
// stderr tail of a failure.
func encode(ctx context.Context, cfg Config, what string, args []string) error {
	tail, err := runChild(ctx, cfg, cfg.FFmpeg, args, filepath.Join(cfg.Scratch, "tmp"))
	return ffmpegOutcome(ctx, cfg, what, err, tail, true)
}

// ffmpegOutcome maps one ffmpeg run's outcome (what names it in the
// log):
//
//   - a clean exit: nil;
//   - ctx ending (the task stopping): ctx's error;
//   - engine_failed from runChild (no start, a failed cleanup): as is;
//   - death by SIGKILL: engine_failed. Nothing in the handler sends it
//     before the child has exited or ctx has ended, so it is the
//     kernel's OOM killer (the task's memory, not the source, is what
//     ran out), and the operator, not the tenant, has to act;
//   - any other failure with the scratch's file system full
//     (Config.diskFull): engine_failed. The task's storage is sized
//     from the source with headroom for the outputs (media.EphemeralGiB),
//     so running out is the engine's sizing, as the OOM killer is, and
//     the operator, not the tenant, has to act (plan 3 Task 6);
//   - any other failure, a crash by another signal included:
//     unreadable. With logTail, the log line carries the last
//     encodeLogTail bytes of ffmpeg's stderr (quoted, so it stays one
//     line), which -loglevel error keeps to errors, never the source's
//     metadata (preflight F19). A run at a louder level (the loudness
//     pass) passes logTail false, and nothing of its stderr is logged.
func ffmpegOutcome(ctx context.Context, cfg Config, what string, err error, tail []byte, logTail bool) error {
	var je jobError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &je) && je.code == media.CodeEngineFailed:
		return err
	case killedBySIGKILL(err):
		// engine.encode.killed (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg (%s) was killed by SIGKILL, likely out of memory", what)
		return jobError{media.CodeEngineFailed}
	case cfg.diskFull(cfg.Scratch):
		// engine.encode.scratch_full (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg (%s) failed with the scratch disk full", what)
		return jobError{media.CodeEngineFailed}
	case !logTail:
		// engine.encode.failed_unlogged (approved, Luna pass 5).
		cfg.Logf("codec: ffmpeg (%s) failed; its diagnostics are not logged", what)
		return jobError{media.CodeUnreadable}
	}
	// engine.encode.failed (approved, Luna pass 5).
	cfg.Logf("codec: ffmpeg (%s) failed: %q", what, tail[max(0, len(tail)-encodeLogTail):])
	return jobError{media.CodeUnreadable}
}
