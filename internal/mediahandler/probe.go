package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// probeTimeout bounds the probe, both passes (spec §6: a probe over
// 60 s is unreadable).
const probeTimeout = 60 * time.Second

// maxProbeOutput is the most of ffprobe's JSON the handler reads; more
// is unreadable.
const maxProbeOutput = 1 << 20

// codecWhitelist is every ffmpeg run's -codec_whitelist (plan 3's
// Global Constraints): the decoders for the codecs check accepts. It is
// enforced where frames are decoded for an output, on the streams the
// encode maps (ffmpegInputArgs), and not on ffprobe: ffprobe 7.1 opens a
// decoder for every stream and exits when one is not on the list, so an
// MP3 with JPEG cover art or a video with a subtitle stream would be
// unreadable (plan 3 Task 3 fix 1, Astra P1; shown on Debian's 7.1.5).
const codecWhitelist = "h264,hevc,vp8,vp9,av1,libdav1d,aac,opus,libopus,vorbis,libvorbis,mp3,mp3float,flac," +
	"pcm_u8,pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be,pcm_s32le,pcm_s32be,pcm_f32le,pcm_f32be,pcm_f64le,pcm_f64be,pcm_alaw,pcm_mulaw"

// videoCodecs are the video codec names check accepts (spec §6).
var videoCodecs = map[string]bool{"h264": true, "hevc": true, "vp8": true, "vp9": true, "av1": true}

// audioCodecs are the audio codec names check accepts: AAC, Opus,
// Vorbis, MP3, FLAC, and exactly the PCM codecs the decoder allow-list
// names (preflight F18: any other pcm_* would pass the check and then
// be refused by ffmpeg as unreadable).
var audioCodecs = func() map[string]bool {
	m := map[string]bool{"aac": true, "opus": true, "vorbis": true, "mp3": true, "flac": true}
	for _, name := range strings.Split(codecWhitelist, ",") {
		if strings.HasPrefix(name, "pcm_") {
			m[name] = true
		}
	}
	return m
}()

// maxDecodePixels is every ffprobe and ffmpeg run's -max_pixels: the
// decoders refuse a frame with more, so a bomb's header cannot make
// them allocate it, during the probe or the encode. It is not
// media.MaxPixels (check holds sources to that): libavcodec checks the
// stride-aligned size, so at exactly 3840x2160 a portrait 2160x3840
// H.264, which check accepts, is refused as 2176x3840 (shown on
// Debian's 7.1.5). MaxSide squared leaves room for any alignment of a
// source check accepts. A source over it is unreadable, as ffprobe
// fails on it, rather than source_dimensions.
const maxDecodePixels = media.MaxSide * media.MaxSide

// probeEntries are the fields ffprobe prints: what parseProbe reads and
// nothing else, so the source's tags (a title, a location), but for a
// stream's rotate tag, never reach the handler's memory.
const probeEntries = "format=duration" +
	":stream=index,codec_type,codec_name,width,height,sample_aspect_ratio,avg_frame_rate,r_frame_rate,color_transfer,channels,duration" +
	":stream_disposition=attached_pic:stream_tags=rotate" +
	":stream_side_data=side_data_type,rotation,dv_profile"

// grantedByClass is JobLimits.GrantedBy when the class's granted
// duration bounds the job (internal/mediajobs/dispatch.go); anything
// else is the allowance.
const grantedByClass = "class"

// refuseDolbyVision5 is the spike's ruling (plan 1): true refuses Dolby
// Vision profile 5 as unsupported_hdr; false decodes it as HEVC and
// tone-maps it. False: the spike had no profile 5 sample to test (its
// report; spec §11 A7). A variable so the test can set it.
var refuseDolbyVision5 = false

// maxDurationMS is where a parsed duration saturates: far over every
// maximum, so a header claiming more is source_too_long, and far under
// int64's range, so a sum of two cannot overflow.
const maxDurationMS = int64(1) << 50

// probeFacts are what the checks and the encodes need from ffprobe.
// An absent stream's index is -1. Rotation is the display matrix's, in
// ffprobe's sense (degrees counter-clockwise: an iPhone portrait clip
// is -90), one of -90, 0, 90, 180. SARNum:SARDen is the video's
// sample (pixel) aspect ratio, 0:0 when ffprobe gives none (square).
type probeFacts struct {
	VideoIndex, AudioIndex  int
	Width, Height, Rotation int
	SARNum, SARDen          int
	FPS                     float64
	HDR                     bool
	DolbyVisionProfile      int
	VideoCodec, AudioCodec  string
	Channels                int
	DurationMS              int64
}

// inputArgs are the input options every ffprobe and ffmpeg run shares:
// only the file protocol, the sniffed demuxer forced, external
// references off for mov, and the decoders' pixel bound.
func inputArgs(demuxer string) []string {
	args := []string{"-protocol_whitelist", "file", "-f", demuxer}
	if demuxer == "mov" {
		args = append(args, "-enable_drefs", "0")
	}
	return append(args, "-max_pixels", strconv.Itoa(maxDecodePixels))
}

// probeArgs are ffprobe's arguments for the source: the shared input
// options, then extra, then the fixed input path. -loglevel error
// keeps the source's metadata (a title, a comment, a location) off
// stderr and so out of the task's log (preflight F19). ffprobe has no
// -nostats (it refuses the option: Debian's 7.1.5) and prints no
// progress.
func probeArgs(cfg Config, demuxer string, extra ...string) []string {
	args := append([]string{"-hide_banner", "-loglevel", "error"}, inputArgs(demuxer)...)
	args = append(args, extra...)
	return append(args, "-i", sourcePath(cfg))
}

// ffmpegInputArgs are an ffmpeg run's arguments up to and including the
// input: quiet (-loglevel error, preflight F19), no stdin, the shared
// input options and the decoder allow-list. The encodes (plan 3 Tasks 4
// and 5) follow them with an explicit -map of the chosen streams only,
// so a stream ffmpeg would refuse to decode is one nothing maps.
func ffmpegInputArgs(cfg Config, demuxer string) []string {
	return ffmpegInputArgsAt(cfg, demuxer, "error")
}

// ffmpegInputArgsAt is ffmpegInputArgs at another -loglevel. Only the
// loudness pass uses one (info, where loudnorm prints its measurement),
// and that pass's stderr, which then holds the source's metadata, is
// never logged (measureLoudness, preflight F19).
func ffmpegInputArgsAt(cfg Config, demuxer, loglevel string) []string {
	args := append([]string{"-hide_banner", "-nostats", "-loglevel", loglevel, "-nostdin"}, inputArgs(demuxer)...)
	return append(args, "-codec_whitelist", codecWhitelist, "-i", sourcePath(cfg))
}

// probe runs ffprobe on the source with the sniffed demuxer forced and
// answers its facts for preset. The duration is the header's
// (parseProbe); when it has none, a second pass reads the chosen
// stream's packets (video-720p: the video; audio-aac: the audio) and
// takes the largest pts+duration. The two passes
// share one probeTimeout. Failures:
//
//   - ffprobe failing, overrunning maxProbeOutput, answering what
//     parseProbe refuses, or missing probeTimeout: unreadable;
//   - a stream to time but no packet time: unreadable;
//   - ffprobe not starting, or its cleanup failing: engine_failed;
//   - ctx ending (the task stopping): ctx's error.
func probe(ctx context.Context, cfg Config, demuxer, preset string) (probeFacts, error) {
	timeout := cfg.probeTimeout
	if timeout <= 0 {
		timeout = probeTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir := filepath.Join(cfg.Scratch, "tmp")

	out := &capBuffer{max: maxProbeOutput}
	tail, err := runChildTo(pctx, cfg, cfg.FFprobe, probeArgs(cfg, demuxer, "-show_entries", probeEntries, "-of", "json"), dir, out)
	if err := probeFailed(ctx, cfg, tail, err); err != nil {
		return probeFacts{}, err
	}
	if out.over {
		// engine.probe.unusable (approved, Luna pass 5).
		cfg.Logf("codec: ffprobe's answer is over %d bytes", maxProbeOutput)
		return probeFacts{}, jobError{media.CodeUnreadable}
	}
	f, err := parseProbe(out.buf.Bytes(), preset)
	if err != nil {
		// engine.probe.unparsable (approved, Luna pass 5). err names a
		// field or a fixed reason, never a value.
		cfg.Logf("codec: ffprobe's answer is unusable: %v", err)
		return probeFacts{}, jobError{media.CodeUnreadable}
	}
	if f.DurationMS > 0 {
		return f, nil
	}
	// The chosen stream: under audio-aac parseProbe takes no video, so
	// this is the audio there, and the video (else the audio) under
	// video-720p.
	index := f.VideoIndex
	if index < 0 {
		index = f.AudioIndex
	}
	if index < 0 {
		// Nothing to time: check answers no_video or no_audio first.
		return f, nil
	}
	var pm packetMax
	tail, err = runChildTo(pctx, cfg, cfg.FFprobe, probeArgs(cfg, demuxer,
		"-select_streams", strconv.Itoa(index), "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0"), dir, &pm)
	if err := probeFailed(ctx, cfg, tail, err); err != nil {
		return probeFacts{}, err
	}
	if f.DurationMS = pm.result(); f.DurationMS <= 0 {
		// engine.probe.no_duration (approved, Luna pass 5).
		cfg.Logf("codec: the source has no duration in its header or its packets")
		return probeFacts{}, jobError{media.CodeUnreadable}
	}
	return f, nil
}

// probeLogTail is how much of a failed ffprobe's stderr reaches the log.
const probeLogTail = 4 << 10

// probeFailed maps one ffprobe run's outcome: nil for a clean exit;
// ctx's error when the task is stopping; engine_failed as runChild
// gave it; anything else unreadable, logged with the last probeLogTail
// bytes of ffprobe's stderr (quoted, so it stays one line and cannot
// forge another).
func probeFailed(ctx context.Context, cfg Config, tail []byte, err error) error {
	var je jobError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &je) && je.code == media.CodeEngineFailed:
		return err
	case errors.Is(err, context.DeadlineExceeded):
		// engine.probe.timeout (approved, Luna pass 5).
		cfg.Logf("codec: ffprobe did not finish in time")
		return jobError{media.CodeUnreadable}
	}
	// engine.probe.failed (approved, Luna pass 5). The tail is ffprobe's
	// stderr at -loglevel error: its errors, never the payload.
	cfg.Logf("codec: ffprobe failed: %q", tail[max(0, len(tail)-probeLogTail):])
	return jobError{media.CodeUnreadable}
}

// ffprobe's -of json answer, the parts parseProbe reads.
type ffOutput struct {
	Streams []ffStream `json:"streams"`
	Format  struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

type ffStream struct {
	Index         int    `json:"index"`
	CodecType     string `json:"codec_type"`
	CodecName     string `json:"codec_name"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	SAR           string `json:"sample_aspect_ratio"`
	AvgFrameRate  string `json:"avg_frame_rate"`
	RFrameRate    string `json:"r_frame_rate"`
	ColorTransfer string `json:"color_transfer"`
	Channels      int    `json:"channels"`
	Duration      string `json:"duration"`
	Disposition   struct {
		AttachedPic int `json:"attached_pic"`
	} `json:"disposition"`
	Tags struct {
		Rotate string `json:"rotate"`
	} `json:"tags"`
	SideData []struct {
		Type      string   `json:"side_data_type"`
		Rotation  *float64 `json:"rotation"`
		DVProfile *int     `json:"dv_profile"`
	} `json:"side_data_list"`
}

// Side data types, as ffprobe names them.
const (
	sideDisplayMatrix = "Display Matrix"
	sideDolbyVision   = "DOVI configuration record"
)

// parseProbe reads ffprobe's -show_entries probeEntries -of json answer
// for preset. ffprobe is trusted to answer in its shape, but it has
// read hostile input, so parseProbe refuses anything negative or
// malformed in what it takes rather than pass it on. Rules (plan 3
// Task 3):
//
//   - streams whose disposition.attached_pic is 1 (cover art) are
//     skipped; the first remaining video (video-720p only: audio-aac
//     takes no video, so nothing of a video stream can refuse an audio
//     job) and the first audio stream are taken, and every other stream
//     is ignored, unread;
//   - rotation from the display matrix side data, else the rotate tag
//     (clockwise, so negated), rounded to a multiple of 90;
//   - FPS from avg_frame_rate, r_frame_rate only when the average is
//     0/0 (or absent);
//   - HDR when color_transfer is smpte2084 or arib-std-b67, or Dolby
//     Vision side data is present;
//   - duration from format.duration, else the longest of the taken
//     streams' durations (audio-aac: the audio's), else 0 (probe's
//     packet pass), rounded up to the millisecond.
//
// An unknown preset is an error.
func parseProbe(b []byte, preset string) (probeFacts, error) {
	video := preset == media.PresetVideo720p
	if !video && preset != media.PresetAudioAAC {
		return probeFacts{}, errors.New("unknown preset")
	}
	var out ffOutput
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&out); err != nil {
		// A json error can quote the input: never pass it on.
		return probeFacts{}, errors.New("not ffprobe's JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return probeFacts{}, errors.New("data after ffprobe's JSON")
	}
	f := probeFacts{VideoIndex: -1, AudioIndex: -1}
	var vs, as *ffStream
	for i := range out.Streams {
		s := &out.Streams[i]
		if s.Disposition.AttachedPic == 1 {
			continue
		}
		switch {
		case s.CodecType == "video" && video && vs == nil:
			vs = s
		case s.CodecType == "audio" && as == nil:
			as = s
		}
	}
	for _, s := range []*ffStream{vs, as} {
		if s != nil && (s.Index < 0 || s.Width < 0 || s.Height < 0 || s.Channels < 0) {
			return probeFacts{}, fmt.Errorf("stream %d has a negative field", max(s.Index, 0))
		}
	}
	var err error
	if vs != nil {
		if err = videoFacts(&f, vs); err != nil {
			return probeFacts{}, err
		}
	}
	if as != nil {
		f.AudioIndex, f.AudioCodec, f.Channels = as.Index, as.CodecName, as.Channels
	}
	if f.DurationMS, err = parseSecondsMS(out.Format.Duration); err != nil {
		return probeFacts{}, fmt.Errorf("format duration: %w", err)
	}
	if f.DurationMS == 0 {
		for _, s := range []*ffStream{vs, as} {
			if s == nil {
				continue
			}
			ms, err := parseSecondsMS(s.Duration)
			if err != nil {
				return probeFacts{}, fmt.Errorf("stream %d duration: %w", s.Index, err)
			}
			f.DurationMS = max(f.DurationMS, ms)
		}
	}
	return f, nil
}

// videoFacts fills f from the taken video stream.
func videoFacts(f *probeFacts, s *ffStream) error {
	f.VideoIndex, f.VideoCodec, f.Width, f.Height = s.Index, s.CodecName, s.Width, s.Height
	fps, err := parseRate(s.AvgFrameRate)
	if err != nil {
		return fmt.Errorf("stream %d avg_frame_rate: %w", s.Index, err)
	}
	if fps < 0 {
		if fps, err = parseRate(s.RFrameRate); err != nil {
			return fmt.Errorf("stream %d r_frame_rate: %w", s.Index, err)
		}
	}
	f.FPS = max(fps, 0)
	if f.SARNum, f.SARDen, err = parseSAR(s.SAR); err != nil {
		return fmt.Errorf("stream %d sample_aspect_ratio: %w", s.Index, err)
	}
	f.HDR = s.ColorTransfer == "smpte2084" || s.ColorTransfer == "arib-std-b67"
	matrix := false
	for _, sd := range s.SideData {
		switch sd.Type {
		case sideDisplayMatrix:
			if sd.Rotation != nil && !matrix {
				f.Rotation, matrix = quarterTurns(*sd.Rotation), true
			}
		case sideDolbyVision:
			f.HDR = true
			if sd.DVProfile != nil {
				f.DolbyVisionProfile = *sd.DVProfile
			}
		}
	}
	if !matrix && s.Tags.Rotate != "" {
		r, err := strconv.Atoi(s.Tags.Rotate)
		if err != nil {
			return fmt.Errorf("stream %d rotate tag is not an integer", s.Index)
		}
		f.Rotation = quarterTurns(-float64(r))
	}
	return nil
}

// quarterTurns rounds degrees to the nearest multiple of 90 in
// (-180, 180].
func quarterTurns(deg float64) int {
	q := int(math.Round(math.Mod(deg, 360)/90)) * 90 // -360..360
	switch {
	case q <= -180:
		q += 360
	case q > 180:
		q -= 360
	}
	return q
}

// maxSARTerm bounds a sample aspect ratio's terms (the codecs' fields
// are 16 bits); a larger one is no ratio.
const maxSARTerm = 1 << 16

// parseSAR reads an ffprobe sample aspect ratio "num:den" of positive
// integers up to maxSARTerm. "", "N/A", "0:1" and anything with a zero
// term are none (0, 0): square pixels.
func parseSAR(s string) (num, den int, err error) {
	if s == "" || s == "N/A" {
		return 0, 0, nil
	}
	n, d, ok := strings.Cut(s, ":")
	num64, err1 := strconv.ParseUint(n, 10, 63)
	den64, err2 := strconv.ParseUint(d, 10, 63)
	if !ok || err1 != nil || err2 != nil {
		return 0, 0, errors.New("not a ratio of non-negative integers")
	}
	if num64 == 0 || den64 == 0 || num64 > maxSARTerm || den64 > maxSARTerm {
		return 0, 0, nil
	}
	return int(num64), int(den64), nil
}

// parseRate reads an ffprobe rational "num/den" of non-negative
// integers. "0/0" and "" are no rate, answered as -1.
func parseRate(s string) (float64, error) {
	if s == "" || s == "0/0" {
		return -1, nil
	}
	n, d, ok := strings.Cut(s, "/")
	num, err1 := strconv.ParseUint(n, 10, 63)
	den, err2 := strconv.ParseUint(d, 10, 63)
	if !ok || err1 != nil || err2 != nil || den == 0 {
		return 0, errors.New("not a rational of non-negative integers")
	}
	return float64(num) / float64(den), nil
}

// parseSecondsMS reads a duration ffprobe prints as decimal seconds
// ("12.345000"), rounded up to the millisecond. "" and "N/A" are no
// duration (0). Anything but digits with at most one point (a sign, an
// exponent, NaN, Inf) is an error. Past maxDurationMS it saturates.
func parseSecondsMS(s string) (int64, error) {
	if s == "" || s == "N/A" {
		return 0, nil
	}
	us, ok := parseMicros(s)
	if !ok || us < 0 {
		return 0, errors.New("not a duration")
	}
	return microsToMS(us), nil
}

// microsToMS rounds microseconds up to milliseconds.
func microsToMS(us int64) int64 {
	if us <= 0 {
		return us / 1000
	}
	return min((us+999)/1000, maxDurationMS)
}

// maxMicros is maxDurationMS in microseconds: where parseMicros
// saturates.
const maxMicros = maxDurationMS * 1000

// parseMicros reads [-]digits[.digits] as microseconds, rounding a
// seventh decimal or later up (toward +inf), saturating at ±maxMicros.
func parseMicros(s string) (int64, bool) {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" || !allDigits(whole) || !allDigits(frac) || (strings.Contains(s, ".") && frac == "") {
		return 0, false
	}
	var us int64
	for _, c := range whole {
		us = us*10 + int64(c-'0')
		if us > maxMicros/1_000_000 {
			if neg {
				return -maxMicros, true
			}
			return maxMicros, true
		}
	}
	us *= 1_000_000
	scale := int64(100_000)
	rest := false
	for i, c := range frac {
		if i < 6 {
			us += int64(c-'0') * scale
			scale /= 10
		} else if c != '0' {
			rest = true
		}
	}
	if neg {
		return -us, true // rounding a negative toward +inf drops the rest
	}
	if rest {
		us++
	}
	return min(us, maxMicros), true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// check applies spec §6's checks to f in the spec's order and answers
// the first failure as a jobError, or nil:
//
//  1. no video stream (video-720p) or no audio stream (audio-aac);
//  2. video codec not h264, hevc, vp8, vp9 or av1 (video-720p only);
//  3. audio codec not aac, opus, vorbis, mp3, flac or an allow-listed
//     pcm_* (any taken audio stream: a video's too);
//  4. (video-720p) a side over media.MaxSide, or more pixels than
//     media.MaxDimensions: source_dimensions (no positive size:
//     unreadable);
//  5. (video-720p) over media.MaxFPS: source_frame_rate;
//  6. longer than MaxHiMS (video above 1080p, media.Above1080p), else
//     MaxHDRMS (an HDR video; 0 is MaxMS, and it is held to MaxMS),
//     else MaxMS: source_too_long (no positive duration: unreadable);
//  7. (video-720p) above 1080p when Above1080pNeedsLong (the short
//     class, spec §11 A7): needs_long_class;
//  8. longer than GrantedMS: needs_long_class when the class granted
//     it, else allowance_exceeded;
//  9. Dolby Vision profile 5, only when refuseDolbyVision5:
//     unsupported_hdr.
//
// An unknown preset is engine_failed: the payload was validated.
func check(f probeFacts, preset string, l media.JobLimits) error {
	video := preset == media.PresetVideo720p
	switch {
	case video && f.VideoIndex < 0:
		return jobError{media.CodeNoVideo}
	case preset == media.PresetAudioAAC && f.AudioIndex < 0:
		return jobError{media.CodeNoAudio}
	case !video && preset != media.PresetAudioAAC:
		return jobError{media.CodeEngineFailed}
	case video && !videoCodecs[f.VideoCodec]:
		return jobError{media.CodeUnsupportedVideoCodec}
	case f.AudioIndex >= 0 && !audioCodecs[f.AudioCodec]:
		return jobError{media.CodeUnsupportedAudioCodec}
	}
	if video {
		switch {
		case f.Width <= 0 || f.Height <= 0:
			return jobError{media.CodeUnreadable}
		case f.Width > media.MaxSide || f.Height > media.MaxSide || int64(f.Width)*int64(f.Height) > media.MaxPixels:
			return jobError{media.CodeSourceDimensions}
		case f.FPS < 0:
			return jobError{media.CodeUnreadable}
		case f.FPS > media.MaxFPS:
			return jobError{media.CodeSourceFrameRate}
		}
	}
	if f.DurationMS <= 0 {
		return jobError{media.CodeUnreadable}
	}
	hi := video && media.Above1080p(f.Width, f.Height)
	maxMS := l.MaxMS
	switch {
	case hi:
		maxMS = l.MaxHiMS
	case video && f.HDR && l.MaxHDRMS > 0:
		maxMS = min(l.MaxHDRMS, l.MaxMS)
	}
	if f.DurationMS > maxMS {
		return jobError{media.CodeSourceTooLong}
	}
	if hi && l.Above1080pNeedsLong {
		return jobError{media.CodeNeedsLongClass}
	}
	if f.DurationMS > l.GrantedMS {
		if l.GrantedBy == grantedByClass {
			return jobError{media.CodeNeedsLongClass}
		}
		return jobError{media.CodeAllowanceExceeded}
	}
	if video && refuseDolbyVision5 && f.DolbyVisionProfile == 5 {
		return jobError{media.CodeUnsupportedHDR}
	}
	return nil
}

// inspectSource sniffs, probes and checks the downloaded source,
// answering the demuxer and facts the encodes use. Sniff refusing it
// means ffprobe never runs. probed is true once the probe has read the
// source, the check's refusal included: f then holds what it read.
func inspectSource(ctx context.Context, cfg Config, p media.Payload) (demuxer string, f probeFacts, probed bool, err error) {
	head, err := readHead(sourcePath(cfg))
	if err != nil {
		// engine.codec.source_unopenable (approved, Luna pass 5). The error
		// names the scratch path only.
		cfg.Logf("codec: the downloaded source cannot be read: %v", err)
		return "", probeFacts{}, false, jobError{media.CodeEngineFailed}
	}
	demuxer, err = sniff(head, p.Preset)
	if err != nil {
		return "", probeFacts{}, false, err
	}
	f, err = probe(ctx, cfg, demuxer, p.Preset)
	if err != nil {
		return "", probeFacts{}, false, err
	}
	if err := check(f, p.Preset, p.Limits); err != nil {
		return "", f, true, err
	}
	return demuxer, f, true, nil
}

// ProbeFailure is the failure result the handler writes for a source
// ffprobe described as probeJSON (its first pass, -of json, with a
// duration) when the job's checks refuse it under preset and l: the code
// and errorFacts, or unreadable with no facts when the answer does not
// parse. ok is false when the checks accept the source. It is finish's
// own construction (failureResult), so the console's tests can hold
// their failure results to what the handler writes.
func ProbeFailure(execution, preset string, l media.JobLimits, probeJSON []byte) (r media.Result, ok bool) {
	f, err := parseProbe(probeJSON, preset)
	if err != nil {
		return failureResult(execution, media.CodeUnreadable, nil), true
	}
	var je jobError
	if err := check(f, preset, l); errors.As(err, &je) {
		return failureResult(execution, je.code, errorFacts(f, preset)), true
	}
	return media.Result{}, false
}

// capBuffer keeps the first max bytes written to it and notes whether
// more came; it never fails a write, so the child is never blocked or
// killed by a full pipe.
type capBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		c.over = true
		c.buf.Write(p[:max(room, 0)])
	} else {
		c.buf.Write(p)
	}
	return len(p), nil
}

// maxPacketLine is the longest packet line packetMax reads; a longer
// one is skipped.
const maxPacketLine = 128

// packetMax reads the packet pass's "pts_time,duration_time[,...]"
// lines as they stream and keeps the largest pts+duration, in
// microseconds; a line whose two fields do not parse is skipped. It holds one line at a time,
// whatever the stream's length.
type packetMax struct {
	line  []byte
	long  bool // the current line passed maxPacketLine
	best  int64
	found bool
}

func (p *packetMax) Write(b []byte) (int, error) {
	for _, c := range b {
		if c == '\n' {
			p.endLine()
			continue
		}
		if len(p.line) >= maxPacketLine {
			p.long = true
			continue
		}
		p.line = append(p.line, c)
	}
	return len(b), nil
}

func (p *packetMax) endLine() {
	line, long := strings.TrimSpace(string(p.line)), p.long
	p.line, p.long = p.line[:0], false
	if long {
		return
	}
	// The first two fields; anything after them (ffprobe ends a packet
	// that carries side data with an empty field, "0.994000,0.020000,"
	// on Debian's 7.1.5) is not read.
	fields := strings.SplitN(line, ",", 3)
	if len(fields) < 2 {
		return
	}
	pts, dur := fields[0], fields[1]
	end, ok := parseMicros(pts)
	if !ok {
		return
	}
	if dur != "N/A" {
		d, ok := parseMicros(dur)
		if !ok || d < 0 {
			return
		}
		end += d
	}
	if !p.found || end > p.best {
		p.best, p.found = end, true
	}
}

// result is the largest end seen, rounded up to the millisecond; 0 for
// none (or none after zero). A last line without a newline counts.
func (p *packetMax) result() int64 {
	if len(p.line) > 0 || p.long {
		p.endLine()
	}
	if !p.found || p.best <= 0 {
		return 0
	}
	return microsToMS(p.best)
}
