package mediahandler

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/media"
)

// audio-aac's loudness (spec §5.1, astra R6-5): one linear gain, the
// smaller of the gain that brings the integrated loudness to targetLUFS
// and the gain that brings the true peak to ceilingDBTP less
// codecHeadroomDB, the true peak the AAC encode may add. The ceiling
// wins, so a quiet source with a loud moment ends below the target, and
// dynamics are never compressed. codecHeadroomDB is provisional until
// plan 1's spike measures it (plan 3 Task 5). The headroom cannot stop
// every overshoot (the native AAC encoder adds 0.6 to 5 dB on some
// transients), so encodeAudioUnderCeiling measures the encoded file
// and encodes once more, lower, when it is over the ceiling (fix 1).
const (
	targetLUFS      = -16.0
	ceilingDBTP     = -1.5
	codecHeadroomDB = 0.5
)

// gateLUFS is BS.1770's absolute gate: ebur128 answers it (-70.0) for
// a source with nothing over it, so only a loudness over it is
// measurable.
const gateLUFS = -70.0

// meterPrecisionDB is half a unit of the meter's summary, which prints
// one decimal: a true peak printed -2.9 may be -2.85, so every true
// peak is taken that much higher before the ceiling is compared with
// it (fix 1).
const meterPrecisionDB = 0.05

// reencodeMarginDB is how much further than the measured excess the
// second encode lowers the gain.
const reencodeMarginDB = 0.3

// meterFilter is the loudness meter: BS.1770 integrated loudness and
// true peak (4x oversampled), printed once, as a summary, when the
// graph ends. Not loudnorm: its first pass counts its 3 s lookahead
// twice, so a short clip with gated quiet parts measured up to 9 LU off
// (fix 1).
const meterFilter = "ebur128=peak=true:framelog=quiet"

// measureFormat makes the measure pass and the encode mix down alike:
// planar float, where swresample does not normalise the downmix matrix.
// Without it an integer-PCM source (s16 WAV, s32 FLAC) with more than
// two channels negotiated an integer downmix in the measure pass,
// normalised, and measured 7.66 dB (5.1) or 9.95 dB (7.1) quieter than
// the encode mixed it (fix 1). audioArgs uses it too.
const measureFormat = ":sample_rates=48000:sample_fmts=fltp"

// measureArgs are the loudness pass: what audioArgs encodes (the same
// input, stream, strip and grant, the same layout, rate and sample
// format), through meterFilter into the null muxer. -loglevel info,
// because ebur128 prints its summary at that level; at that level
// ffmpeg also prints the source's metadata, so measureLoudness never
// logs this run's stderr (preflight F19). layout is audioLayout's.
// Every path is cfg's (preflight F21).
func measureArgs(cfg Config, f probeFacts, p media.Payload, demuxer, layout string) []string {
	args := ffmpegInputArgsAt(cfg, demuxer, "info")
	args = append(args, "-map", "0:"+strconv.Itoa(f.AudioIndex), "-vn")
	args = append(args, stripArgs(p)...)
	return append(args,
		"-af", "aformat=channel_layouts="+layout+measureFormat+","+meterFilter,
		"-f", "null", "-")
}

// outputMeterArgs meter the encoded <scratch>/out/audio.mp4 as the
// loudness pass meters the source: its one audio stream, through
// meterFilter, at -loglevel info. The file is ffmpeg's own output, but
// ffmpeg has read hostile input, so it gets the same input options as
// the source (the mov demuxer forced, no external references) and an
// AAC-only decoder list.
func outputMeterArgs(cfg Config) []string {
	args := append([]string{"-hide_banner", "-nostats", "-loglevel", "info", "-nostdin"}, inputArgs("mov")...)
	return append(args, "-codec_whitelist", "aac", "-i", outPath(cfg, audioNames[0]),
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-af", meterFilter, "-f", "null", "-")
}

// meterPrefix begins the log line ebur128 prints its summary under:
// "[Parsed_ebur128_<n> @ 0x…] Summary:".
var meterPrefix = []byte("[Parsed_ebur128_")

// parseMeter reads ebur128's summary from a pass's stderr: the lines
// after the last line beginning with meterPrefix, up to the next line
// that is not indented, of which it reads "I: <n> LUFS" (integrated
// loudness) and, under "True peak:", "Peak: <n> dBFS" (the true peak,
// dBTP). "-inf" is a number here; "nan" is not. Only a line's start counts, after a
// newline: ffmpeg prints the source's tags indented, a tag's every line
// included, so a tag cannot forge the summary; and the stderr's first
// byte, where runChild's tail may have cut a tag's line, is not a
// line's start. ebur128 prints when the graph ends, after the source
// has been read, so the last such line is the summary. measurable is
// isMeasurable's. A missing, truncated or malformed summary is an
// error; no error quotes the stderr, which holds the source's tags.
func parseMeter(stderr []byte) (inputI, inputTP float64, measurable bool, err error) {
	at := bytes.LastIndex(stderr, append([]byte{'\n'}, meterPrefix...))
	if at < 0 {
		return 0, 0, false, errors.New("no ebur128 summary")
	}
	lines := strings.Split(string(stderr[at+1:]), "\n")
	var gotI, gotTP, truePeak bool
	for _, line := range lines[1:] {
		if line != "" && line[0] != ' ' {
			break // the summary's end: the next log line
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == "True" && fields[1] == "peak:":
			truePeak = true
		case len(fields) == 3 && fields[0] == "I:" && fields[2] == "LUFS" && !gotI:
			if inputI, err = strconv.ParseFloat(fields[1], 64); err != nil || math.IsNaN(inputI) {
				return 0, 0, false, errors.New("the ebur128 summary's I is not a number")
			}
			gotI = true
		case len(fields) == 3 && fields[0] == "Peak:" && fields[2] == "dBFS" && truePeak && !gotTP:
			if inputTP, err = strconv.ParseFloat(fields[1], 64); err != nil || math.IsNaN(inputTP) {
				return 0, 0, false, errors.New("the ebur128 summary's true peak is not a number")
			}
			gotTP = true
		}
	}
	if !gotI || !gotTP {
		return 0, 0, false, errors.New("the ebur128 summary has no I or no true peak")
	}
	return inputI, inputTP, isMeasurable(inputI, inputTP), nil
}

// isMeasurable reports whether a source has a loudness to normalise:
// an integrated loudness that is a number strictly over gateLUFS, and
// a true peak that is a number. Silence (-70.0 and -inf), anything at
// or under the gate, and a missing peak are not: such a source gets no
// gain.
func isMeasurable(inputI, inputTP float64) bool {
	finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
	return finite(inputI) && finite(inputTP) && inputI > gateLUFS
}

// gainDB is the one linear gain, in dB: 0 when the source is not
// measurable, else min(targetLUFS − I, (ceilingDBTP − codecHeadroomDB)
// − (TP + meterPrecisionDB)), rounded down to the hundredth so the
// two-decimal volume= that carries it never asks for more than the
// ceiling allows. The tiny epsilon keeps a gain that is a whole number
// of hundredths from losing one to float error.
func gainDB(inputI, inputTP float64, measurable bool) float64 {
	if !measurable || !isMeasurable(inputI, inputTP) {
		return 0
	}
	g := min(targetLUFS-inputI, (ceilingDBTP-codecHeadroomDB)-(inputTP+meterPrecisionDB))
	return floorHundredth(g)
}

// floorHundredth rounds g down to the hundredth.
func floorHundredth(g float64) float64 { return math.Floor(g*100+1e-9) / 100 }

// meter runs one meter pass (what names it in the log) and answers
// ebur128's summary. Nothing of its stderr, at -loglevel info, is
// logged: a failed run as ffmpegOutcome maps it, quietly; no summary in
// a run that exited 0 is unreadable. The stderr is dropped on return.
func meter(ctx context.Context, cfg Config, what string, args []string) (inputI, inputTP float64, measurable bool, err error) {
	tail, err := runChild(ctx, cfg, cfg.FFmpeg, args, filepath.Join(cfg.Scratch, "tmp"))
	defer clear(tail)
	if err := ffmpegOutcome(ctx, cfg, what, err, tail, false); err != nil {
		return 0, 0, false, err
	}
	inputI, inputTP, measurable, err = parseMeter(tail)
	if err != nil {
		// engine.loudness.unmeasured (approved, Luna pass 5). err is one of
		// parseMeter's fixed reasons.
		cfg.Logf("codec: ffmpeg (%s) gave no measurement: %v", what, err)
		return 0, 0, false, jobError{media.CodeUnreadable}
	}
	return inputI, inputTP, measurable, nil
}

// measureLoudness runs the loudness pass on the source and answers the
// gain for encodeAudioUnderCeiling. Failures are meter's: the source's
// tags, a location among them, are never logged (preflight F19). What
// is logged is the measurement and the gain, numbers only.
func measureLoudness(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts) (float64, error) {
	layout, _ := audioLayout(f)
	inputI, inputTP, measurable, err := meter(ctx, cfg, "loudness", measureArgs(cfg, f, p, demuxer, layout))
	if err != nil {
		return 0, err
	}
	gain := gainDB(inputI, inputTP, measurable)
	// engine.loudness.gain (approved, Luna pass 5).
	cfg.Logf("codec: loudness %.1f LUFS, true peak %.1f dBTP, measurable %t; gain %.2f dB", inputI, inputTP, measurable, gain)
	return gain, nil
}

// encodeAudioUnderCeiling runs audio-aac's encode with gainDB, then
// meters audio.mp4's true peak. When that, plus meterPrecisionDB, is
// over ceilingDBTP, it encodes once more with the gain lowered by the
// excess plus reencodeMarginDB, still one linear gain and no
// compression; should that one still be over, it is kept and logged,
// never encoded a third time. It applies to every source, one given no
// gain included: the ceiling wins (astra R6-5). It answers the gain
// audio.mp4 was encoded with, which peaks.json must use too (Task 6:
// measureLoudness, this, packageOutput, makePeaks).
func encodeAudioUnderCeiling(ctx context.Context, cfg Config, p media.Payload, demuxer string, f probeFacts, gain float64) (float64, error) {
	if err := encodeAudio(ctx, cfg, p, demuxer, f, gain); err != nil {
		return gain, err
	}
	over, err := outputOverCeiling(ctx, cfg)
	if err != nil || over <= 0 {
		return gain, err
	}
	second := floorHundredth(gain - over - reencodeMarginDB)
	// engine.loudness.over_ceiling (approved, Luna pass 5).
	cfg.Logf("codec: audio.mp4 peaks %.2f dB over the %.1f dBTP ceiling; encoding again at %.2f dB", over, ceilingDBTP, second)
	if err := os.Remove(outPath(cfg, audioNames[0])); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return gain, packageFailed(cfg, audioNames[0], err)
	}
	if err := encodeAudio(ctx, cfg, p, demuxer, f, second); err != nil {
		return second, err
	}
	if over, err = outputOverCeiling(ctx, cfg); err != nil {
		return second, err
	}
	if over > 0 {
		// engine.loudness.still_over (approved, Luna pass 5).
		cfg.Logf("codec: audio.mp4 still peaks %.2f dB over the ceiling after the second encode; kept", over)
	}
	return second, nil
}

// outputOverCeiling meters audio.mp4 and answers how far its true peak,
// plus meterPrecisionDB, is over ceilingDBTP (0 or less: not over; a
// silent file's -inf is not over).
func outputOverCeiling(ctx context.Context, cfg Config) (float64, error) {
	_, tp, _, err := meter(ctx, cfg, "output meter", outputMeterArgs(cfg))
	if err != nil {
		return 0, err
	}
	return tp + meterPrecisionDB - ceilingDBTP, nil
}
