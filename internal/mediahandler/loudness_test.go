package mediahandler

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// TestGainTable: the one linear gain is
// min(-16 - I, (-1.5 - 0.5) - (TP + 0.05)), the target's gain or the
// ceiling's, whichever is smaller, so the ceiling wins and a quiet
// source with a loud moment ends below -16 LUFS; no gain for a source
// with no measurable loudness. The 0.05 is half the meter's 0.1 unit:
// a true peak printed -3.0 may be -2.95. Each expected value is worked
// out beside it. The gain is rounded down to the hundredth, so the
// two-decimal volume= ffmpeg is given never exceeds it.
func TestGainTable(t *testing.T) {
	inf := math.Inf(-1)
	for _, c := range []struct {
		name      string
		i, tp     float64
		want      float64
		whyWinner string
	}{
		// min(-16 - -30, -2 - (-3 + 0.05)) = min(14, 0.95) = +0.95: the
		// output is about -29 LUFS with its peak at -2 dBTP, quieter than
		// -16 because the ceiling wins.
		{"quiet with a loud moment", -30, -3, 0.95, "ceiling"},
		// min(-16 - -20, -2 - -9.95) = min(4, 7.95) = +4: -16 LUFS.
		{"quiet, little peak", -20, -10, 4, "target"},
		// min(-16 - -10, -2 - 0.05) = min(-6, -2.05) = -6: -16 LUFS.
		{"too loud", -10, 0, -6, "target"},
		// min(-16 - -14, -2 - 1.05) = min(-2, -3.05) = -3.05: a source
		// just over the target with its peak over full scale is turned
		// down to the ceiling, and ends at -17.05 LUFS.
		{"loud, peak over full scale", -14, 1, -3.05, "ceiling"},
		// A float source clipping over full scale: min(-16 - -8,
		// -2 - 3.05) = min(-8, -5.05) = -8.
		{"over full scale", -8, 3, -8, "target"},
		// At the target, peak under the ceiling: min(0, -2 - -2.05) =
		// min(0, 0.05) = 0.
		{"already right", -16, -2.1, 0, "target"},
		// The quietest measurable: min(-16 - -69.9, -2 - -59.95) =
		// min(53.9, 57.95) = +53.9.
		{"just over the gate", -69.9, -60, 53.9, "target"},
		// Fractions are rounded down to the hundredth:
		// min(-16 - -29.37, -2 - -3.283) = min(13.37, 1.283) = 1.28;
		{"rounded down", -29.37, -3.333, 1.28, "ceiling"},
		// min(13.37, -2 - -2.896 = 0.896) = 0.89, not the nearest 0.90,
		// which would be 0.004 dB over the ceiling;
		{"never rounded up", -29.37, -2.946, 0.89, "ceiling"},
		// min(-16 - -10.004, -2 - -0.95) = min(-5.996, -1.05) = -6.00
		// (down).
		{"negative rounded down", -10.004, -1, -6, "target"},
		// The meter's one-decimal values are not lost to the float error
		// of the subtraction: min(-16 - -69.6, -2 - -59.95) =
		// min(53.6, 57.95) = 53.6, where float gives 53.599999999999994,
		// which a bare floor makes 53.59.
		{"hundredths kept", -69.6, -60, 53.6, "target"},
		// -2 - (-3.3 + 0.05) is 1.2499999999999996 in float: 1.25.
		{"tenths plus the half unit kept", -20, -3.3, 1.25, "ceiling"},
		// Not measurable: no gain.
		{"silence", -70, inf, 0, "none"},
		{"at the gate", -70, -60, 0, "none"},
		{"below the gate, peak heard", inf, -77.9, 0, "none"},
		{"under -70", -75, -60, 0, "none"},
		{"a peak that is not a number", -20, math.NaN(), 0, "none"},
		{"no peak", -20, inf, 0, "none"},
		{"a loudness that is not a number", math.NaN(), -10, 0, "none"},
		{"+inf", math.Inf(1), -10, 0, "none"},
	} {
		got := gainDB(c.i, c.tp, isMeasurable(c.i, c.tp))
		if got != c.want {
			t.Errorf("%s (I %v, TP %v): gain %v, want %v (%s wins)", c.name, c.i, c.tp, got, c.want, c.whyWinner)
		}
		// The volume= argument never asks for more than the exact gain.
		if c.whyWinner != "none" {
			exact := min(targetLUFS-c.i, ceilingDBTP-codecHeadroomDB-(c.tp+meterPrecisionDB))
			arg := strings.TrimSuffix(strings.TrimPrefix(volumeFilter(got), "volume="), "dB")
			v, err := strconv.ParseFloat(arg, 64)
			if err != nil || v > exact+1e-9 {
				t.Errorf("%s: volume=%s over the exact gain %v", c.name, arg, exact)
			}
		}
	}
	// The constants themselves (spec §5.1; the headroom is the spike's;
	// half the meter's unit; fix 1's margin).
	if targetLUFS != -16 || ceilingDBTP != -1.5 || codecHeadroomDB != 0.5 || meterPrecisionDB != 0.05 || reencodeMarginDB != 0.3 {
		t.Errorf("constants %v %v %v %v %v", targetLUFS, ceilingDBTP, codecHeadroomDB, meterPrecisionDB, reencodeMarginDB)
	}
	// measurable false is no gain whatever the numbers.
	if g := gainDB(-30, -3, false); g != 0 {
		t.Errorf("not measurable: %v", g)
	}
	// A measurable flag set on numbers that are not is still no gain.
	for _, c := range [][2]float64{{math.Inf(-1), -3}, {-30, math.NaN()}, {-75, -3}, {-70, -3}} {
		if g := gainDB(c[0], c[1], true); g != 0 {
			t.Errorf("I %v TP %v forced measurable: %v", c[0], c[1], g)
		}
	}
}

// meterFixture reads testdata/loudnorm/<name>, the real ffmpeg's
// stderr from the loudness pass (provenance.txt).
func meterFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "loudnorm", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// summary is an ebur128 summary as the real one is laid out, with I and
// the true peak given, after a line of noise and before the muxer's
// lines.
func summary(i, tp string) string {
	return "noise before\n[Parsed_ebur128_1 @ 0x7f00] Summary:\n\n  Integrated loudness:\n    I:         " + i +
		" LUFS\n    Threshold: -30.0 LUFS\n\n  Loudness range:\n    LRA:         0.0 LU\n    Threshold: -40.0 LUFS\n" +
		"    LRA low:   -20.0 LUFS\n    LRA high:  -20.0 LUFS\n\n  True peak:\n    Peak:      " + tp +
		" dBFS\n[out#0/null @ 0x5600] video:0KiB audio:2250KiB\nsize=N/A time=00:00:03.00\n"
}

// TestParseMeterTail: the measurement is the summary after the last
// line that begins with ebur128's log prefix. The fixture is the real
// ffmpeg's whole stderr for a source whose tags hold a forged summary:
// ffmpeg prints tags indented, so the forgery is not taken. A truncated
// summary, none, one missing I or the true peak, or with a value that
// is not a number is an error; I at the gate or a -inf peak is not
// measurable.
func TestParseMeterTail(t *testing.T) {
	real := meterFixture(t, "peaky-forged-tags.stderr")
	if !strings.Contains(string(real), "I:         -5.0 LUFS") {
		t.Fatal("the fixture lost its forged summary")
	}
	i, tp, ok, err := parseMeter(real)
	if err != nil || !ok {
		t.Fatalf("real tail: %v %v", ok, err)
	}
	// The real summary (provenance.txt), not the forged -5.0/-60.0.
	if i != -31 || tp != -2.9 {
		t.Errorf("real tail: I %v TP %v", i, tp)
	}
	// Cut anywhere before the summary's start, as runChild's 64 KiB tail
	// may cut a long input dump, it parses the same.
	start := strings.LastIndex(string(real), "[Parsed_ebur128_")
	for _, cut := range []int{1, 100, start - 1} {
		if gi, gtp, _, err := parseMeter(real[cut:]); err != nil || gi != i || gtp != tp {
			t.Errorf("cut at %d: %v %v %v", cut, gi, gtp, err)
		}
	}
	// Cut exactly at the summary's prefix: the first byte is not a
	// line's start, so an error.
	if _, _, _, err := parseMeter(real[start:]); err == nil {
		t.Error("a tail starting at the prefix: no error")
	}
	// Truncated before the true peak: an error, never the forged one.
	peak := strings.LastIndex(string(real), "    Peak:")
	for _, cut := range []int{peak, peak - 20, start + 40} {
		if _, _, _, err := parseMeter(real[:cut]); err == nil {
			t.Errorf("truncated at %d: no error", cut)
		}
	}
	// The forged summary alone (ebur128 printed nothing): an error.
	if _, _, _, err := parseMeter(real[:start]); err == nil {
		t.Error("only the forged, indented summary: no error")
	}

	silence := meterFixture(t, "silence.stderr")
	i, tp, ok, err = parseMeter(silence)
	if err != nil || ok || i != -70 || !math.IsInf(tp, -1) {
		t.Errorf("silence: I %v TP %v measurable %v err %v", i, tp, ok, err)
	}

	for _, c := range []struct {
		name, tail string
		i, tp      float64
		ok         bool
		err        bool
	}{
		{"plain", summary("-20.5", "-10.2"), -20.5, -10.2, true, false},
		{"at the gate", summary("-70.0", "-60.0"), -70, -60, false, false},
		{"just over the gate", summary("-69.9", "-60.0"), -69.9, -60, true, false},
		{"under the gate", summary("-inf", "-77.9"), math.Inf(-1), -77.9, false, false},
		{"no peak", summary("-20.0", "-inf"), -20, math.Inf(-1), false, false},
		{"two summaries: the last", summary("-1.0", "-1.0") + summary("-30.0", "-3.0"), -30, -3, true, false},
		// The tail's first byte may be mid-line (a cut tag): not a
		// line's start.
		{"at the very start", strings.TrimPrefix(summary("-30.0", "-3.0"), "noise before\n"), 0, 0, false, true},
		{"not a number", summary("loud", "-3.0"), 0, 0, false, true},
		{"a peak that is not a number", summary("-20.0", "x"), 0, 0, false, true},
		{"nan", summary("nan", "-3.0"), 0, 0, false, true},
		{"nan peak", summary("-20.0", "nan"), 0, 0, false, true},
		{"empty", summary("", "-3.0"), 0, 0, false, true},
		{"no true peak section", strings.Replace(summary("-20.0", "-3.0"), "  True peak:\n", "", 1), 0, 0, false, true},
		{"a sample peak only", strings.Replace(summary("-20.0", "-3.0"), "True peak:", "Sample peak:", 1), 0, 0, false, true},
		{"after the summary's end", "\n[Parsed_ebur128_1 @ 0x1] Summary:\n[out#0/null @ 0x1] x\n    I: -20.0 LUFS\n  True peak:\n    Peak: -3.0 dBFS\n", 0, 0, false, true},
		{"prefix not at a line start", "\n  [Parsed_ebur128_0 @ 0x1] Summary:\n    I: -1.0 LUFS\n  True peak:\n    Peak: -1.0 dBFS\n", 0, 0, false, true},
		{"nothing", "", 0, 0, false, true},
		{"truncated", "\n[Parsed_ebur128_0 @ 0x1] Summary:\n\n  Integrated loudness:\n    I:   -20.0 LUFS\n  True pe", 0, 0, false, true},
	} {
		i, tp, ok, err := parseMeter([]byte(c.tail))
		if (err != nil) != c.err {
			t.Errorf("%s: err %v", c.name, err)
			continue
		}
		if c.err {
			continue
		}
		if ok != c.ok || i != c.i || tp != c.tp {
			t.Errorf("%s: I %v TP %v measurable %v, want %v %v %v", c.name, i, tp, ok, c.i, c.tp, c.ok)
		}
	}
	// No error quotes the tail (it holds the source's tags).
	for _, tail := range []string{summary("SECRET-7", "-3.0"), summary("-1.0", "SECRET-7"), "\n[Parsed_ebur128_0 @ 0x1] SECRET-7", "SECRET-7"} {
		if _, _, _, err := parseMeter([]byte(tail)); err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("error %v", err)
		}
	}
}

// TestMeasureArgs: the loudness pass reads exactly what the audio
// encode reads (the same input, map, strip and grant, the same layout
// at 48 kHz in planar float) at -loglevel info, where ebur128 prints,
// into the null muxer; every path is under cfg.Scratch (preflight
// F21).
func TestMeasureArgs(t *testing.T) {
	cfg := Config{Scratch: "/srv/scratch-7"}
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	p.Limits.GrantedMS = 90500
	f := probeFacts{VideoIndex: -1, AudioIndex: 3, AudioCodec: "opus", Channels: 1, DurationMS: 90000}
	in := ffmpegInputArgs(cfg, "matroska")
	in[slices.Index(in, "-loglevel")+1] = "info"
	want := append(in,
		"-map", "0:3", "-vn", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", "90.500",
		"-af", "aformat=channel_layouts=mono:sample_rates=48000:sample_fmts=fltp,ebur128=peak=true:framelog=quiet",
		"-f", "null", "-")
	got := measureArgs(cfg, f, p, "matroska", "mono")
	if !slices.Equal(got, want) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	if !slices.Contains(got, "/srv/scratch-7/in/source") {
		t.Error("input not under cfg.Scratch")
	}
	// The encode's arguments, from the input to the -af's aformat, are
	// the same.
	enc := audioArgs(cfg, f, p, "matroska", 0)
	ei, mi := slices.Index(enc, "-af"), slices.Index(got, "-af")
	encHead, measHead := slices.Clone(enc[:ei]), slices.Clone(got[:mi])
	measHead[slices.Index(measHead, "-loglevel")+1] = "error"
	if !slices.Equal(encHead, measHead) {
		t.Errorf("measure reads other than the encode:\n%q\n%q", measHead, encHead)
	}
	aformat := "aformat=channel_layouts=mono:sample_rates=48000:sample_fmts=fltp,"
	if !strings.HasPrefix(enc[ei+1], aformat) || !strings.HasPrefix(got[mi+1], aformat) {
		t.Errorf("encode -af %q, measure -af %q", enc[ei+1], got[mi+1])
	}
	// Every other ffmpeg run stays at -loglevel error.
	for _, args := range [][]string{audioArgs(cfg, f, p, "matroska", 0), peaksArgs(cfg, f, p, "matroska", 0)} {
		if argAfter(args, "-loglevel") != "error" {
			t.Errorf("-loglevel %q", argAfter(args, "-loglevel"))
		}
	}
}

// TestOutputMeterArgs: audio.mp4's one audio stream, under cfg.Scratch,
// with the source's input options and AAC alone decoded, through the
// same meter.
func TestOutputMeterArgs(t *testing.T) {
	want := []string{"-hide_banner", "-nostats", "-loglevel", "info", "-nostdin",
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-max_pixels", fmt.Sprint(maxDecodePixels),
		"-codec_whitelist", "aac", "-i", "/srv/scratch-7/out/audio.mp4",
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-af", "ebur128=peak=true:framelog=quiet", "-f", "null", "-"}
	if got := outputMeterArgs(Config{Scratch: "/srv/scratch-7"}); !slices.Equal(got, want) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

// TestMeasureLayoutMatchesTheEncode: whatever the channel count, 0 and
// a negative one included, the pass measures the layout and sample
// format the encode writes.
func TestMeasureLayoutMatchesTheEncode(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	for _, ch := range []int{-1, 0, 1, 2, 6, 64} {
		f := probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "flac", Channels: ch, DurationMS: 1000}
		layout, _ := audioLayout(f)
		m := argAfter(measureArgs(cfg, f, p, "flac", layout), "-af")
		e := argAfter(audioArgs(cfg, f, p, "flac", 0), "-af")
		want := "aformat=channel_layouts=" + layout + ":sample_rates=48000:sample_fmts=fltp,"
		if !strings.HasPrefix(m, want) || !strings.HasPrefix(e, want) {
			t.Errorf("%d channels: measure %q, encode %q", ch, m, e)
		}
		if (ch == 1) != (layout == "mono") {
			t.Errorf("%d channels: %s", ch, layout)
		}
	}
}
