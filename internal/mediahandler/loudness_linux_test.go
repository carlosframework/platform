//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// fakeTags is what a fake loudness pass prints as the source's tags,
// as ffmpeg does at -loglevel info: none of it may reach the log.
const fakeTags = "Input #0, mov,mp4,m4a,3gp,3g2,mj2, from '/scratch/in/source':\n  Metadata:\n" +
	"    title           : TITLE-SECRET-7\n    location        : +48.8584+002.2945/\n"

func init() {
	// meter-<case> print the tags, then (or not) an ebur128 summary, as
	// the loudness pass does, and exit 0, or 1 for -fails.
	for name, stderr := range map[string]string{
		"meter-ceiling": fakeTags + summary("-30.0", "-3.0"),
		"meter-silence": fakeTags + summary("-70.0", "-inf"),
		"meter-none":    fakeTags + "[out#0/null @ 0x5600] Output file is empty\n",
		"meter-fails":   fakeTags + "[aist#0:0/aac @ 0x5600] Error while decoding stream: TITLE-SECRET-7\n",
	} {
		fakeScenarios[name] = func([]string) int {
			fmt.Fprint(os.Stderr, stderr)
			if strings.HasSuffix(name, "-fails") {
				return 1
			}
			return 0
		}
	}
	// ceiling-<case> encode as "encode" does (one byte to the output,
	// which must not exist) and answer the n-th output meter run with
	// the n-th true peak, or no summary past the list.
	for name, peaks := range map[string][]string{
		"ceiling-under":     {"-1.6"},
		"ceiling-edge":      {"-1.5", "-2.0"},
		"ceiling-over":      {"-1.1", "-1.9"},
		"ceiling-still":     {"-1.0", "-1.2"},
		"ceiling-silent":    {"-inf"},
		"ceiling-nosummary": nil,
	} {
		fakeScenarios[name] = func(args []string) int {
			if !slices.Contains(args, "null") {
				return fakeWriteOutput(args)
			}
			n := fakeMeterRuns()
			if n < 1 || n > len(peaks) {
				fmt.Fprintln(os.Stderr, "[out#0/null @ 0x5600] no summary")
				return 0
			}
			fmt.Fprint(os.Stderr, summary("-20.0", peaks[n-1]))
			return 0
		}
	}
	// peaks writes fakePeakSamples to its last argument, the raw file,
	// which must not exist (ffmpeg without -y).
	fakeScenarios["peaks"] = func(args []string) int {
		f, err := os.OpenFile(args[len(args)-1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, err = f.Write(s16le(fakePeakSamples()))
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			return 1
		}
		return 0
	}
	// peaks-none exits 0 having written nothing.
	fakeScenarios["peaks-none"] = func([]string) int { return 0 }
	// peaks-link-outside leaves the raw file a symlink to a file of
	// samples outside the scratch, made by the test;
	// peaks-link-inside, to one it writes beside it, which os.Root
	// alone would follow.
	fakeScenarios["peaks-link-outside"] = func(args []string) int {
		return fakeLink(os.Getenv("MEDIA_FAKE_LINK_TARGET"), args[len(args)-1])
	}
	fakeScenarios["peaks-link-inside"] = func(args []string) int {
		raw := args[len(args)-1]
		if err := os.WriteFile(raw+".other", s16le(fakePeakSamples()), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			return 1
		}
		return fakeLink(filepath.Base(raw)+".other", raw)
	}
}

// fakeLink makes link a symlink to target.
func fakeLink(target, link string) int {
	if err := os.Symlink(target, link); err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return 1
	}
	return 0
}

// fakePeakSamples are the fake peaks pass's samples: 3,000, each
// slice's three a ramp to i·32 in magnitude.
func fakePeakSamples() []int16 {
	s := make([]int16, 3000)
	for i := range s {
		v := int16((i / 3) * 32)
		if i%2 == 1 {
			v = -v
		}
		s[i] = v
	}
	return s
}

// fakeMeterRuns counts the recorded runs into the null muxer, this
// one included (runFake records before it runs the scenario).
func fakeMeterRuns() int {
	b, err := os.ReadFile(os.Getenv(fakeRecordEnv))
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, `"null"`) {
			n++
		}
	}
	return n
}

// audioJob is an audio-aac payload and facts for the fakes.
func audioJob(channels int) (media.Payload, probeFacts) {
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	return p, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: channels, DurationMS: 3000}
}

// TestMeasureLoudnessOutcomes: one run of measureArgs; the gain from
// its summary (I -30, TP -3: min(14, -2 - -2.95 = 0.95) = +0.95); no
// gain for silence; no summary, or a failed run, is unreadable;
// SIGKILL is engine_failed; a stopping task is its context's error.
// Whatever happens, nothing of the run's stderr, which holds the
// source's tags, is logged (F19).
func TestMeasureLoudnessOutcomes(t *testing.T) {
	for _, c := range []struct {
		scenario string
		channels int
		want     string
		gain     float64
	}{
		{"meter-ceiling", 2, "nil", 0.95},
		{"meter-ceiling", 1, "nil", 0.95},
		{"meter-ceiling", 0, "nil", 0.95},
		{"meter-silence", 2, "nil", 0},
		{"meter-none", 2, media.CodeUnreadable, 0},
		{"meter-fails", 2, media.CodeUnreadable, 0},
		// No channel count the probe answers is divided by: a run that
		// cannot decode is unreadable like any other.
		{"meter-fails", 0, media.CodeUnreadable, 0},
		{"die-sigsegv", 2, media.CodeUnreadable, 0},
		{"die-sigkill", 2, media.CodeEngineFailed, 0},
	} {
		name := fmt.Sprintf("%s, %d channels", c.scenario, c.channels)
		cfg, record := fakeConfig(t, c.scenario)
		var logs []string
		cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		p, f := audioJob(c.channels)
		gain, err := measureLoudness(context.Background(), cfg, p, "mov", f)
		if codeOf(err) != c.want || gain != c.gain {
			t.Errorf("%s: gain %v, %s; want %v, %s", name, gain, codeOf(err), c.gain, c.want)
		}
		runs := fakeRuns(t, record)
		layout, _ := audioLayout(f)
		if len(runs) != 1 || !slices.Equal(runs[0].Args, measureArgs(cfg, f, p, "mov", layout)) {
			t.Errorf("%s: runs %+v", name, runs)
		}
		all := strings.Join(logs, "\n")
		if strings.Contains(all, "SECRET") || strings.Contains(all, "48.8584") || strings.Contains(all, "Metadata") {
			t.Errorf("%s: the source's tags were logged: %q", name, logs)
		}
		if len(logs) == 0 {
			t.Errorf("%s: nothing logged", name)
		}
	}
	cfg, _ := fakeConfig(t, "block")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p, f := audioJob(2)
	if _, err := measureLoudness(ctx, cfg, p, "mov", f); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopping task: %v", err)
	}
}

// TestEncodeAudioUnderCeiling: the encode, then the output meter; when
// the true peak plus 0.05 is over -1.5 dBTP, audio.mp4 is removed and
// encoded once more with the gain lowered by the excess plus 0.3, and
// metered again; a second overshoot is kept and logged, never a third
// encode. Each expected gain is worked out beside it, from a first
// gain of +1 (or 0).
func TestEncodeAudioUnderCeiling(t *testing.T) {
	for _, c := range []struct {
		scenario    string
		gain, final float64
		runs        int
		want, log   string
	}{
		// -1.6 + 0.05 = -1.55: not over.
		{"ceiling-under", 1, 1, 2, "nil", ""},
		// -1.5 + 0.05 = -1.45: 0.05 over; 1 - 0.05 - 0.3 = 0.65.
		{"ceiling-edge", 1, 0.65, 4, "nil", "encoding again at 0.65 dB"},
		// -1.1 + 0.05 = -1.05: 0.45 over; 1 - 0.45 - 0.3 = 0.25.
		{"ceiling-over", 1, 0.25, 4, "nil", "encoding again at 0.25 dB"},
		// A source given no gain is held to the ceiling too:
		// 0 - 0.45 - 0.3 = -0.75.
		{"ceiling-over", 0, -0.75, 4, "nil", "encoding again at -0.75 dB"},
		// -1.0: 0.55 over, 1 - 0.85 = 0.15; then -1.2: still 0.35 over,
		// kept.
		{"ceiling-still", 1, 0.15, 4, "nil", "still peaks 0.35 dB over"},
		// Silence is never over.
		{"ceiling-silent", 1, 1, 2, "nil", ""},
		{"ceiling-nosummary", 1, 1, 2, media.CodeUnreadable, "gave no measurement"},
		{"fail", 1, 1, 1, media.CodeUnreadable, "ffmpeg (audio) failed"},
	} {
		name := fmt.Sprintf("%s at %v dB", c.scenario, c.gain)
		cfg, record := fakeConfig(t, c.scenario)
		var logs []string
		cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		p, f := audioJob(2)
		final, err := encodeAudioUnderCeiling(context.Background(), cfg, p, "mov", f, c.gain)
		if codeOf(err) != c.want || (err == nil && final != c.final) {
			t.Errorf("%s: %v, %s; want %v, %s", name, final, codeOf(err), c.final, c.want)
		}
		runs := fakeRuns(t, record)
		if len(runs) != c.runs {
			t.Fatalf("%s: %d runs, want %d", name, len(runs), c.runs)
		}
		want := [][]string{audioArgs(cfg, f, p, "mov", c.gain), outputMeterArgs(cfg), audioArgs(cfg, f, p, "mov", c.final), outputMeterArgs(cfg)}
		for i, r := range runs {
			if !slices.Equal(r.Args, want[i]) {
				t.Errorf("%s: run %d:\n got %q\nwant %q", name, i, r.Args, want[i])
			}
		}
		all := strings.Join(logs, "\n")
		if c.log == "" && strings.Contains(all, "ceiling") {
			t.Errorf("%s: logged %q", name, logs)
		}
		if c.log != "" && !strings.Contains(all, c.log) {
			t.Errorf("%s: logged %q, want %q", name, logs, c.log)
		}
	}
}

// TestMakePeaks: one run of peaksArgs with the gain; peaks.json is
// writePeaks of computePeaks over what it wrote, for the duration
// given; peaks.raw is gone after. A stale peaks.raw is removed first. A
// run that wrote nothing is unreadable; a raw file left as a symlink is
// refused, not followed (engine_failed), as is an existing peaks.json;
// a failed run is unreadable and writes no peaks.json.
func TestMakePeaks(t *testing.T) {
	p, f := audioJob(2)
	cfg, record := fakeConfig(t, "peaks")
	raw := filepath.Join(cfg.Scratch, "tmp", peaksRaw)
	if err := os.WriteFile(raw, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := makePeaks(context.Background(), cfg, p, "mov", f, -3.5, 2999); err != nil {
		t.Fatal(err)
	}
	runs := fakeRuns(t, record)
	if len(runs) != 1 || !slices.Equal(runs[0].Args, peaksArgs(cfg, f, p, "mov", -3.5)) {
		t.Errorf("runs %+v", runs)
	}
	got, err := os.ReadFile(outPath(cfg, "peaks.json"))
	if err != nil {
		t.Fatal(err)
	}
	peaks, err := computePeaks(bytes.NewReader(s16le(fakePeakSamples())), 3000)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := writePeaks(&want, 2999, peaks); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Errorf("peaks.json %.120s", got)
	}
	// Slice i holds samples 3i..3i+2, magnitudes i·32: 999 → 249.
	if peaks[0] != 0 || peaks[999] != 249 {
		t.Errorf("peaks %d %d", peaks[0], peaks[999])
	}
	if _, err := os.Lstat(raw); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("peaks.raw left behind: %v", err)
	}
	// peaks.json is created, never overwritten.
	runs0 := len(fakeRuns(t, record))
	if err := makePeaks(context.Background(), cfg, p, "mov", f, 0, 2999); codeOf(err) != media.CodeEngineFailed {
		t.Errorf("existing peaks.json: %s", codeOf(err))
	}
	if n := len(fakeRuns(t, record)); n != runs0+1 {
		t.Errorf("%d runs", n-runs0)
	}

	for _, c := range []struct{ scenario, want string }{
		{"peaks-none", media.CodeUnreadable},
		{"peaks-link-outside", media.CodeEngineFailed},
		{"peaks-link-inside", media.CodeEngineFailed},
		{"fail", media.CodeUnreadable},
		{"die-sigkill", media.CodeEngineFailed},
	} {
		cfg, _ := fakeConfig(t, c.scenario)
		target := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(target, s16le([]int16{32767, 32767}), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.extraEnv = append(cfg.extraEnv, "MEDIA_FAKE_LINK_TARGET="+target)
		if err := makePeaks(context.Background(), cfg, p, "mov", f, 0, 1000); codeOf(err) != c.want {
			t.Errorf("%s: %s, want %s", c.scenario, codeOf(err), c.want)
		}
		if _, err := os.Lstat(outPath(cfg, "peaks.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: peaks.json written: %v", c.scenario, err)
		}
	}
}

// Real-binary tests (realffmpeg_test.go says how they skip). The
// sources are made here by the real ffmpeg from aevalsrc, so their
// loudness is known; testdata/loudnorm/provenance.txt records the
// commands and the binary.

// loudnessSources are aevalsrc expressions at 48 kHz, with what
// Debian's 7.1.5 meter (ebur128, one decimal) measures for each and the
// gain that follows: min(-16 - I, -2 - (TP + 0.05)).
var loudnessSources = []struct {
	name, expr string
	layout     string // "" for aevalsrc's mono
	seconds    int
	i, tp      float64
	gain       float64
	wins       string
}{
	// A quiet tone, 20 s, with a loud 50 ms burst at 3 s: I -31.0, TP
	// -2.9: min(15.0, -2 - -2.85 = 0.85) = +0.85, ending about -30 LUFS
	// with its peak near -2 dBTP: the ceiling wins.
	{"peaky", "0.02*sin(2*PI*440*t)+if(between(t\\,3\\,3.05)\\,0.7*sin(2*PI*1000*t)\\,0)", "", 20, -31, -2.9, 0.85, "ceiling"},
	// The same in 6 s, where the tone falls under BS.1770's relative
	// gate and only the burst counts: I -15.1, TP -2.9:
	// min(-0.9, 0.85) = -0.9. loudnorm measured -28.01 here and the
	// output came out at -14.3 LUFS (fix 1).
	{"peaky-6s", "0.02*sin(2*PI*440*t)+if(between(t\\,3\\,3.05)\\,0.7*sin(2*PI*1000*t)\\,0)", "", 6, -15.1, -2.9, -0.9, "target"},
	// The reviewer's "b18": the tone with a 1 s burst at 0.18 over
	// 10 s: I -19.0, TP -14.0: min(3.0, 11.95) = +3.
	{"b18", "0.02*sin(2*PI*440*t)+if(between(t\\,4\\,5)\\,0.18*sin(2*PI*1000*t)\\,0)", "", 10, -19, -14, 3, "target"},
	// A quiet steady tone: I -29.7, TP -26.0: min(13.7, 23.95) = +13.7.
	{"quiet", "0.05*sin(2*PI*440*t)", "", 6, -29.7, -26, 13.7, "target"},
	// The same in stereo, one channel in antiphase (a mono mix of it
	// would cancel; the stereo layout is measured): I -26.7, TP -26.0:
	// min(10.7, 23.95) = +10.7.
	{"quiet-stereo", "0.05*sin(2*PI*440*t)|-0.05*sin(2*PI*440*t)", "stereo", 6, -26.7, -26, 10.7, "target"},
	// A hot tone: I -4.1, TP -0.4: min(-11.9, -1.65) = -11.9.
	{"hot", "0.95*sin(2*PI*440*t)", "", 6, -4.1, -0.4, -11.9, "target"},
	// 50 ms noise bursts every 0.5 s: I -16.7, TP -0.9: min(0.7, -1.15)
	// = -1.15. The AAC encode overshoots its -2 dBTP aim to about -1.1,
	// so it is encoded again, lower (fix 1's ruling).
	{"noise-bursts", "0.02*sin(2*PI*440*t)+if(lt(mod(t\\,0.5)\\,0.05)\\,0.5*(2*random(0)-1)\\,0)", "", 6, -16.7, -0.9, -1.15, "ceiling, encoded again"},
	// Under the gate: -70.0, TP -80.0: no gain.
	{"under-the-gate", "0.0001*sin(2*PI*440*t)", "", 6, -70, -80, 0, "none"},
	// Silence: -70.0, -inf: no gain.
	{"silence", "0", "", 6, -70, math.Inf(-1), 0, "none"},
}

// loudnessSource is the loudnessSources row named name.
func loudnessSource(t *testing.T, name string) int {
	t.Helper()
	for i, s := range loudnessSources {
		if s.name == name {
			return i
		}
	}
	t.Fatalf("no source %s", name)
	return -1
}

// makeAudioSource writes a FLAC of expr, seconds long (and tags,
// name=value), to the scratch's source with the real ffmpeg, arguments
// unsplit.
func makeAudioSource(t *testing.T, cfg Config, expr, layout string, seconds int, tags ...string) {
	t.Helper()
	_ = os.Remove(sourcePath(cfg))
	src := "aevalsrc=" + expr + ":s=48000:d=" + strconv.Itoa(seconds)
	if layout != "" {
		src += ":c=" + layout
	}
	args := []string{"-f", "lavfi", "-i", src}
	for _, tag := range tags {
		args = append(args, "-metadata", tag)
	}
	runFFmpegArgs(t, cfg, append(args, "-c:a", "flac", "-f", "flac", sourcePath(cfg))...)
}

// runFFmpegArgs runs the real ffmpeg with args, unsplit, quietly.
func runFFmpegArgs(t *testing.T, cfg Config, args ...string) {
	t.Helper()
	args = append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)
	cmd := exec.Command(cfg.FFmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", args, err, stderr.String())
	}
}

// forgedTags are a title and a comment whose lines forge an ebur128
// summary of I -5, TP -60 (gain min(-11, 57.95) = -11, were it taken).
var forgedTags = []string{
	"title=TITLE-SECRET-7",
	"comment=x\n[Parsed_ebur128_9 @ 0x1] Summary:\n\n  Integrated loudness:\n    I:         -5.0 LUFS\n\n  True peak:\n    Peak:      -60.0 dBFS\n",
}

// audioPayload is an audio-aac payload with the class's limits.
func audioPayload() media.Payload {
	return media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
}

// TestRegenerateLoudnormFixtures rewrites testdata/loudnorm from the
// real loudness pass when CARLOS_MEDIA_REGEN_FIXTURES=1: the whole
// stderr (not only runChild's tail) of measureArgs over "peaky" with
// forgedTags, and over "silence".
func TestRegenerateLoudnormFixtures(t *testing.T) {
	if os.Getenv(regenEnv) != "1" {
		t.Skipf("set %s=1 to rewrite testdata/loudnorm", regenEnv)
	}
	cfg := realConfig(t)
	for file, name := range map[string]string{"peaky-forged-tags.stderr": "peaky", "silence.stderr": "silence"} {
		s := loudnessSources[loudnessSource(t, name)]
		var tags []string
		if name == "peaky" {
			tags = forgedTags
		}
		makeAudioSource(t, cfg, s.expr, s.layout, s.seconds, tags...)
		f, err := probe(context.Background(), cfg, "flac", media.PresetAudioAAC)
		if err != nil {
			t.Fatal(err)
		}
		layout, _ := audioLayout(f)
		tail, err := runChild(context.Background(), cfg, cfg.FFmpeg, measureArgs(cfg, f, audioPayload(), "flac", layout), "")
		if err != nil {
			t.Fatal(err)
		}
		// The test's scratch path is the machine's: write the default.
		tail = bytes.ReplaceAll(tail, []byte(cfg.Scratch), []byte(DefaultScratch))
		if err := os.WriteFile(filepath.Join("testdata", "loudnorm", file), tail, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// ebur128 measures path's audio with ffmpeg's ebur128 directly, not
// through the handler: integrated loudness and true peak, from its
// summary.
func ebur128(t *testing.T, cfg Config, path string) (i, tp float64) {
	t.Helper()
	out := ffmpegInfo(t, cfg, "-i", path, "-map", "0:a", "-af", "ebur128=peak=true", "-f", "null", "-")
	field := func(name string) float64 {
		at := strings.LastIndex(out, "\n    "+name+":")
		if at < 0 {
			t.Fatalf("no %s in ebur128's summary", name)
		}
		return parseFloat(t, strings.Fields(out[at+len(name)+6:])[0])
	}
	return field("I"), field("Peak")
}

// TestRealLoudness: for each source, the gain is the table's (the
// arithmetic is worked beside each row, from what the meter measures),
// and audio.mp4, after encodeAudioUnderCeiling, either measures -16
// LUFS within 0.5 LU, or is quieter with its true peak near the
// ceiling; none is over -1.5 dBTP (spec §9). Silence stays silent. A
// forged summary in the tags is not taken, and nothing is logged but
// the measurement (and, for the source the encode overshoots, the
// second encode).
func TestRealLoudness(t *testing.T) {
	cfg := realConfig(t)
	for _, s := range loudnessSources {
		t.Run(s.name, func(t *testing.T) {
			var logs []string
			cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
			makeAudioSource(t, cfg, s.expr, s.layout, s.seconds, forgedTags...)
			for _, n := range audioNames {
				_ = os.Remove(outPath(cfg, n))
			}
			p := audioPayload()
			f, err := probe(context.Background(), cfg, "flac", media.PresetAudioAAC)
			if err != nil {
				t.Fatal(err)
			}
			if err := check(f, p.Preset, p.Limits); err != nil {
				t.Fatal(err)
			}
			gain, err := measureLoudness(context.Background(), cfg, p, "flac", f)
			if err != nil {
				t.Fatal(err)
			}
			if gain != s.gain {
				t.Errorf("gain %v, want %v (%s)", gain, s.gain, s.wins)
			}
			// The arithmetic from the table's measurements.
			if want := gainDB(s.i, s.tp, isMeasurable(s.i, s.tp)); want != s.gain {
				t.Errorf("table: gainDB(%v, %v) = %v, not %v", s.i, s.tp, want, s.gain)
			}
			if want := fmt.Sprintf("codec: loudness %.1f LUFS, true peak %.1f dBTP", s.i, s.tp); len(logs) != 1 || !strings.HasPrefix(logs[0], want) {
				t.Errorf("logged %q, want %q", logs, want)
			}

			final, err := encodeAudioUnderCeiling(context.Background(), cfg, p, "flac", f, gain)
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(logs, "\n")
			if strings.Contains(all, "SECRET") || strings.Contains(all, "Parsed_ebur128_9") {
				t.Errorf("logged %q", logs)
			}
			again := strings.HasSuffix(s.wins, "encoded again")
			if again != (final != gain) || again != strings.Contains(all, "encoding again") || strings.Contains(all, "still peaks") {
				t.Errorf("gain %v, then %v: logged %q", gain, final, logs)
			}
			oi, otp := ebur128(t, cfg, outPath(cfg, "audio.mp4"))
			t.Logf("output: I %.1f LUFS, true peak %.1f dBTP, gain %.2f dB", oi, otp, final)
			switch {
			case s.wins == "target":
				if math.Abs(oi-targetLUFS) > 0.5 || otp > ceilingDBTP {
					t.Errorf("output I %v TP %v, want -16 LUFS under -1.5 dBTP", oi, otp)
				}
			case strings.HasPrefix(s.wins, "ceiling"):
				if oi >= targetLUFS || otp > ceilingDBTP || otp < ceilingDBTP-codecHeadroomDB-reencodeMarginDB-1 {
					t.Errorf("output I %v TP %v, want under -16 LUFS with its peak near the ceiling", oi, otp)
				}
			case s.wins == "none":
				// No gain: as quiet as the source, give or take the AAC
				// quantisation at -80 dBFS (about 1 dB).
				if oi > gateLUFS || otp > s.tp+1.5 {
					t.Errorf("output I %v TP %v, want as quiet as the source", oi, otp)
				}
			}

			durationMS := int64(s.seconds) * 1000
			if err := makePeaks(context.Background(), cfg, p, "flac", f, final, durationMS); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(outPath(cfg, "peaks.json"))
			if err != nil {
				t.Fatal(err)
			}
			var pj struct {
				Version    int     `json:"version"`
				DurationMS int64   `json:"duration_ms"`
				Peaks      []uint8 `json:"peaks"`
			}
			if err := json.Unmarshal(b, &pj); err != nil || pj.Version != 1 || pj.DurationMS != durationMS || len(pj.Peaks) != 1000 {
				t.Fatalf("peaks.json %.100s: %v", b, err)
			}
			checkRealPeaks(t, s.name, final, pj.Peaks)
		})
	}
}

// checkRealPeaks holds a source's peaks to what its expression and gain
// give: amplitude a after the gain is a·10^(gain/20)·255 (the mono mix
// of antiphase stereo cancels). A burst of 1 kHz sampled at 8 kHz may
// peak up to 8% under its amplitude.
func checkRealPeaks(t *testing.T, name string, gain float64, peaks []uint8) {
	t.Helper()
	level := func(a float64) float64 { return a * math.Pow(10, gain/20) * 255 }
	near := func(what string, got uint8, want, tol float64) {
		if math.Abs(float64(got)-want) > tol {
			t.Errorf("%s: %s peak %d, want %.1f", name, what, got, want)
		}
	}
	// burst checks a tone at 0.02 with a burst at 0.7 or 0.18 added in
	// slices [from, to], two slices either side left out.
	burst := func(a float64, from, to int) {
		for i, v := range peaks {
			switch {
			case i >= from && i <= to:
				near(fmt.Sprintf("burst slice %d", i), v, level(a+0.02)*0.96, level(a+0.02)*0.05+1)
			case i > 2 && (i < from-2 || i > to+2):
				near(fmt.Sprintf("slice %d", i), v, level(0.02), 1)
			}
		}
	}
	switch name {
	case "peaky": // 3 s to 3.05 s of 20 s
		burst(0.7, 150, 152)
	case "peaky-6s": // 3 s to 3.05 s of 6 s
		burst(0.7, 500, 508)
	case "b18": // 4 s to 5 s of 10 s
		burst(0.18, 400, 499)
	case "quiet", "hot":
		a := map[string]float64{"quiet": 0.05, "hot": 0.95}[name]
		for i, v := range peaks[2:998] {
			near(fmt.Sprintf("slice %d", i+2), v, level(a), 2)
		}
	case "noise-bursts":
		// A burst starts every 0.5 s, slice k·1000/12, and lasts 8
		// slices; each is far over the tone's level(0.02), about 4 (the
		// 8 kHz mix keeps under half of the noise's peak).
		for k := range 12 {
			if i := k*1000/12 + 2; peaks[i] < 5*uint8(level(0.02)) {
				t.Errorf("%s: burst slice %d peak %d", name, k*1000/12+2, peaks[k*1000/12+2])
			}
		}
	default: // antiphase stereo, under the gate, silence
		for i, v := range peaks {
			if v != 0 {
				t.Errorf("%s: slice %d is %d, want 0", name, i, v)
				break
			}
		}
	}
}

// TestRealMultichannelMeasuredAsEncoded (fix 1, Critical): a 5.1 and a
// 7.1 source in integer PCM, s32 FLAC and s16 WAV, are measured at the
// level they are encoded at: the loudness pass's I is what ebur128
// measures of audio.mp4 encoded at 0 dB, within 0.2 LU, and its true
// peak is that of the encode's own downmix (its aformat, written as
// float PCM), within 0.1 dB. audio.mp4's true peak is not compared: on
// these tones, with unequal channel levels, the native AAC encoder
// itself raises it by 2.2 to 4.4 dB, which encodeAudioUnderCeiling,
// not the measurement, answers for. Before planar float was forced on
// both, the measure pass mixed an integer downmix, normalised, 7.66 dB
// (5.1) or 9.95 dB (7.1) under the encode's.
func TestRealMultichannelMeasuredAsEncoded(t *testing.T) {
	cfg := realConfig(t)
	pan := map[string]string{
		"5.1": "pan=5.1|c0=c0|c1=0.8*c0|c2=0.6*c0|c3=0.4*c0|c4=0.7*c0|c5=0.5*c0",
		"7.1": "pan=7.1|c0=c0|c1=0.8*c0|c2=0.6*c0|c3=0.4*c0|c4=0.7*c0|c5=0.5*c0|c6=0.9*c0|c7=0.3*c0",
	}
	for _, c := range []struct{ layout, demuxer, codec, sampleFmt, muxer string }{
		{"5.1", "flac", "flac", "s32", "flac"},
		{"5.1", "wav", "pcm_s16le", "s16", "wav"},
		{"7.1", "flac", "flac", "s32", "flac"},
		{"7.1", "wav", "pcm_s16le", "s16", "wav"},
	} {
		name := c.layout + " " + c.codec
		_ = os.Remove(sourcePath(cfg))
		_ = os.Remove(outPath(cfg, "audio.mp4"))
		runFFmpegArgs(t, cfg, "-f", "lavfi", "-i", "aevalsrc=0.1*sin(2*PI*440*t):s=48000:d=6", "-af", pan[c.layout],
			"-c:a", c.codec, "-sample_fmt", c.sampleFmt, "-f", c.muxer, sourcePath(cfg))
		p := audioPayload()
		f, err := probe(context.Background(), cfg, c.demuxer, media.PresetAudioAAC)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		layout, _ := audioLayout(f)
		mi, mtp, _, err := meter(context.Background(), cfg, "loudness", measureArgs(cfg, f, p, c.demuxer, layout))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := encodeAudio(context.Background(), cfg, p, c.demuxer, f, 0); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		oi, otp := ebur128(t, cfg, outPath(cfg, "audio.mp4"))
		// The encode's downmix, before the codec.
		af := argAfter(audioArgs(cfg, f, p, c.demuxer, 0), "-af")
		mix := filepath.Join(t.TempDir(), "mix.wav")
		runFFmpegArgs(t, cfg, "-i", sourcePath(cfg), "-af", af, "-c:a", "pcm_f32le", "-f", "wav", mix)
		_, dtp := ebur128(t, cfg, mix)
		t.Logf("%s: measured I %.1f TP %.1f; downmix TP %.1f; audio.mp4 at 0 dB: I %.1f TP %.1f", name, mi, mtp, dtp, oi, otp)
		if math.Abs(mi-oi) > 0.2 || math.Abs(mtp-dtp) > 0.1 {
			t.Errorf("%s: measured I %v TP %v, but encoded at I %v, downmix TP %v", name, mi, mtp, oi, dtp)
		}
	}
}

// TestRealZeroChannels: a WAV whose header says 0 channels is
// unreadable at the probe, and the loudness pass, run on it anyway,
// is unreadable too: nothing divides by the count.
func TestRealZeroChannels(t *testing.T) {
	cfg := realConfig(t)
	makeAudioSource(t, cfg, "0.1*sin(2*PI*440*t)", "", 6)
	var b bytes.Buffer
	cmd := exec.Command(cfg.FFmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-f", "flac", "-i", sourcePath(cfg),
		"-c:a", "pcm_s16le", "-f", "wav", "pipe:1")
	cmd.Stdout = &b
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	wav := b.Bytes()
	at := bytes.Index(wav, []byte("fmt "))
	if at < 0 {
		t.Fatal("no fmt chunk")
	}
	wav[at+10], wav[at+11] = 0, 0 // channels
	if err := os.WriteFile(sourcePath(cfg), wav, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := probe(context.Background(), cfg, "wav", media.PresetAudioAAC); codeOf(err) != media.CodeUnreadable {
		t.Errorf("probe: %s", codeOf(err))
	}
	f := probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "pcm_s16le", Channels: 0, DurationMS: 6000}
	if _, err := measureLoudness(context.Background(), cfg, audioPayload(), "wav", f); codeOf(err) != media.CodeUnreadable {
		t.Errorf("loudness: %s", codeOf(err))
	}
}
