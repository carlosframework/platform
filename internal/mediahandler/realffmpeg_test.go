//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// Tests against a real ffmpeg and ffprobe. They skip unless
// CARLOS_MEDIA_FFMPEG and CARLOS_MEDIA_FFPROBE name the binaries, so CI
// stays green without ffmpeg; Debian 13's 7.1.5, unpacked without root,
// is what they were written against (plan 3 Task 3 fix 1 report). An
// LD_LIBRARY_PATH in the test's environment is passed to the children.
//
// Every source is made here by the real ffmpeg, from lavfi's test
// patterns, so nothing in them is hand-written. With
// CARLOS_MEDIA_REGEN_FIXTURES=1, TestRegenerateProbeFixtures rewrites
// testdata/probe from them.
const (
	realFFmpegEnv  = FFmpegEnv
	realFFprobeEnv = FFprobeEnv
	regenEnv       = "CARLOS_MEDIA_REGEN_FIXTURES"
)

// realConfig is a Config on the real binaries with a prepared scratch,
// or skips t.
func realConfig(t *testing.T) Config {
	t.Helper()
	ffmpeg, ffprobe := os.Getenv(realFFmpegEnv), os.Getenv(realFFprobeEnv)
	if ffmpeg == "" || ffprobe == "" {
		t.Skipf("set %s and %s to run against a real ffmpeg", realFFmpegEnv, realFFprobeEnv)
	}
	cfg := Config{FFmpeg: ffmpeg, FFprobe: ffprobe, Scratch: t.TempDir(), Logf: t.Logf}
	if v := os.Getenv("LD_LIBRARY_PATH"); v != "" {
		cfg.extraEnv = []string{"LD_LIBRARY_PATH=" + v}
	}
	if err := prepareScratch(cfg.Scratch); err != nil {
		t.Fatal(err)
	}
	return cfg.withDefaults()
}

// recipe makes one source with the real ffmpeg: args after the global
// options; "OUT" is the output path, "COVER" a 64x64 JPEG. pipe sends
// the output through a pipe, so the muxer cannot seek back and write a
// duration (as a browser's MediaRecorder does not).
type recipe struct {
	demuxer, preset string
	args            string
	pipe            bool
}

var recipes = map[string]recipe{
	// The four stand-ins for Paul's files, made by ffmpeg.
	"iphone-hevc-hlg-portrait": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc2=size=1920x1080:rate=30:d=1 -f lavfi -i sine=d=1:sample_rate=44100 -ac 2 " +
			"-c:v libx265 -preset ultrafast -x265-params log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc -pix_fmt yuv420p10le -color_primaries bt2020 -color_trc arib-std-b67 -colorspace bt2020nc " +
			"-c:a aac -b:a 64k -metadata location=+48.8584+002.2945/ -f mp4 OUT.tmp.mp4 && -display_rotation:v:0 -90 -i OUT.tmp.mp4 -c copy -f mp4 OUT", false},
	"vfr-screen-recording": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc=size=640x400:rate=120:d=2 -vf select='eq(mod(n\\,8)\\,0)+eq(mod(n\\,8)\\,3)' -fps_mode vfr -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	"chrome-webm-opus": {"matroska", media.PresetAudioAAC,
		"-f lavfi -i sine=d=1.01 -c:a libopus -f webm OUT", true},
	// No header durations, video 1 s and audio 3 s.
	"av-no-duration": {"matroska", media.PresetAudioAAC,
		"-f lavfi -i testsrc=size=160x90:rate=10:d=1 -f lavfi -i sine=d=3 -c:v libvpx -deadline realtime -c:a libopus -f matroska OUT", true},
	"mp3-cover-art": {"mp3", media.PresetAudioAAC,
		"-f lavfi -i sine=d=3 -i COVER -map 0:a -map 1:v -c:a libmp3lame -b:a 32k -c:v copy -disposition:v attached_pic -id3v2_version 3 -f mp3 OUT", false},
	"m4a-cover-art": {"mov", media.PresetAudioAAC,
		"-f lavfi -i sine=d=3 -i COVER -map 0:a -map 1:v -c:a aac -b:a 32k -c:v copy -disposition:v attached_pic -f ipod OUT", false},
	"mka-cover-art": {"matroska", media.PresetAudioAAC,
		"-f lavfi -i sine=d=2 -c:a flac -attach COVER -metadata:s:t:0 mimetype=image/jpeg -metadata:s:t:0 filename=cover.jpg -f matroska OUT", false},
	"h264-subtitle": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc=size=160x90:rate=10:d=2 -f lavfi -i sine=d=2 -f srt -i SUBS -map 0 -map 1 -map 2 -c:v libx264 -preset ultrafast -c:a aac -c:s mov_text -f mp4 OUT", false},
	"h264-4k60": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc=size=3840x2160:rate=60:d=0.05 -f lavfi -i sine=d=0.05 -ac 2 -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
	"h264-120fps": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc=size=320x180:rate=120:d=1 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	"wav-mono": {"wav", media.PresetAudioAAC,
		"-f lavfi -i sine=d=2.5 -ac 1 -c:a pcm_s16le -f wav OUT", false},
	"aac-6ch": {"mov", media.PresetAudioAAC,
		"-f lavfi -i sine=d=2 -af pan=5.1|c0=c0|c1=c0|c2=c0|c3=c0|c4=c0|c5=c0 -c:a aac -f ipod OUT", false},
	// For the pixel bounds: a portrait 4K, which check accepts and whose
	// aligned size is over media.MaxPixels; over media.MaxPixels; over
	// the decoders' bound.
	"uhd-portrait":  {"mov", media.PresetVideo720p, "-f lavfi -i testsrc=size=2160x3840:rate=1:d=1 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	"over-pixels":   {"mov", media.PresetVideo720p, "-f lavfi -i testsrc=size=4096x2304:rate=1:d=1 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	"over-decoders": {"mov", media.PresetVideo720p, "-f lavfi -i testsrc=size=4352x4352:rate=1:d=1 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	// Metadata that must never reach a log (preflight F19).
	"location": {"mov", media.PresetVideo720p,
		"-f lavfi -i testsrc=size=160x90:rate=10:d=1 -c:v libx264 -preset ultrafast -metadata location=+48.8584+002.2945/ -metadata title=TITLE-SECRET-7 -metadata comment=COMMENT-SECRET-7 -f mov OUT", false},
}

// makeSource makes name's source with the real ffmpeg at
// <scratch>/in/source, replacing what is there.
func makeSource(t *testing.T, cfg Config, name string) recipe {
	t.Helper()
	r, ok := recipes[name]
	if !ok {
		t.Fatalf("no recipe %s", name)
	}
	dir := t.TempDir()
	out := sourcePath(cfg)
	_ = os.Remove(out)
	cover := filepath.Join(dir, "cover.jpg")
	subs := filepath.Join(dir, "subs.srt")
	if err := os.WriteFile(subs, []byte("1\n00:00:00,000 --> 00:00:01,000\nhello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runFFmpeg(t, cfg, nil, "-f lavfi -i testsrc=size=64x64:rate=1 -frames:v 1 -f image2 "+cover)
	for i, step := range strings.Split(r.args, " && ") {
		step = strings.NewReplacer("OUT.tmp", filepath.Join(dir, "tmp"), "COVER", cover, "SUBS", subs).Replace(step)
		last := i == len(strings.Split(r.args, " && "))-1
		if !last {
			runFFmpeg(t, cfg, nil, step)
			continue
		}
		if r.pipe {
			var b bytes.Buffer
			runFFmpeg(t, cfg, &b, strings.Replace(step, "OUT", "pipe:1", 1))
			if err := os.WriteFile(out, b.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			runFFmpeg(t, cfg, nil, strings.Replace(step, "OUT", out, 1))
		}
	}
	return r
}

// runFFmpeg runs the real ffmpeg directly (not through runChild: this
// makes test sources) with args split on spaces.
func runFFmpeg(t *testing.T, cfg Config, stdout *bytes.Buffer, args string) {
	t.Helper()
	cmd := exec.Command(cfg.FFmpeg, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, strings.Fields(args)...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg %s: %v\n%s", args, err, stderr.String())
	}
}

// realProbeOutput runs the real ffprobe as probe does and answers its
// JSON, and the packet pass's CSV over stream (when >= 0).
func realProbeOutput(t *testing.T, cfg Config, demuxer string, stream int) (jsonOut, csvOut []byte) {
	t.Helper()
	var j, c bytes.Buffer
	if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, probeArgs(cfg, demuxer, "-show_entries", probeEntries, "-of", "json"), "", &j); err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	if stream >= 0 {
		if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, probeArgs(cfg, demuxer,
			"-select_streams", strconv.Itoa(stream), "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0"), "", &c); err != nil {
			t.Fatalf("ffprobe packets: %v", err)
		}
	}
	return j.Bytes(), c.Bytes()
}

// generatedFixtures are the testdata/probe fixtures made from recipes;
// the rest are hand-written (testdata/probe/provenance.txt).
var generatedFixtures = []string{
	"iphone-hevc-hlg-portrait", "vfr-screen-recording", "chrome-webm-opus", "av-no-duration",
	"mp3-cover-art", "m4a-cover-art", "mka-cover-art", "h264-subtitle", "h264-4k60", "h264-120fps", "wav-mono", "aac-6ch",
}

// TestRegenerateProbeFixtures rewrites the generated fixtures from the
// real ffprobe's answers when CARLOS_MEDIA_REGEN_FIXTURES=1. Fixtures
// without a header duration get the packet pass's CSV beside them.
func TestRegenerateProbeFixtures(t *testing.T) {
	if os.Getenv(regenEnv) != "1" {
		t.Skipf("set %s=1 to rewrite testdata/probe", regenEnv)
	}
	cfg := realConfig(t)
	for _, name := range generatedFixtures {
		r := makeSource(t, cfg, name)
		j, _ := realProbeOutput(t, cfg, r.demuxer, -1)
		if err := os.WriteFile(filepath.Join("testdata", "probe", name+".json"), j, 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := parseProbe(j, r.preset)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f.DurationMS > 0 {
			continue
		}
		stream := f.VideoIndex
		if r.preset == media.PresetAudioAAC {
			stream = f.AudioIndex
		}
		_, c := realProbeOutput(t, cfg, r.demuxer, stream)
		if err := os.WriteFile(filepath.Join("testdata", "probe", name+".packets.csv"), c, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRealProbeMatchesFixtures: each generated fixture is what the real
// ffprobe answers for its recipe today (the facts, not the bytes).
func TestRealProbeMatchesFixtures(t *testing.T) {
	cfg := realConfig(t)
	for _, name := range generatedFixtures {
		r := makeSource(t, cfg, name)
		j, _ := realProbeOutput(t, cfg, r.demuxer, -1)
		got, err := parseProbe(j, r.preset)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, err := parseProbe(fixture(t, name), r.preset)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: real ffprobe\n got %+v\nfixture %+v", name, got, want)
		}
	}
}

// realInspect makes name's source and runs inspectSource on it under
// preset.
func realInspect(t *testing.T, cfg Config, name, preset string) (probeFacts, error) {
	t.Helper()
	makeSource(t, cfg, name)
	p := media.Payload{Preset: preset, Limits: limitsFor(preset)}
	_, f, _, err := inspectSource(context.Background(), cfg, p)
	return f, err
}

// TestRealProbeIgnoresCoverArtAndSubtitles (Astra P1): ffprobe runs
// without the decoder allow-list, so cover art and a subtitle stream
// are listed, not refused; the allow-list holds where frames are
// decoded, on the streams the encode maps. Mapping the cover art
// itself is refused by it.
func TestRealProbeIgnoresCoverArtAndSubtitles(t *testing.T) {
	cfg := realConfig(t)
	for _, c := range []struct {
		name, preset, want string
	}{
		{"mp3-cover-art", media.PresetAudioAAC, ""},
		{"m4a-cover-art", media.PresetAudioAAC, ""},
		{"m4a-cover-art", media.PresetVideo720p, media.CodeNoVideo},
		{"mka-cover-art", media.PresetAudioAAC, ""},
		{"mka-cover-art", media.PresetVideo720p, media.CodeNoVideo},
		{"h264-subtitle", media.PresetVideo720p, ""},
		{"h264-subtitle", media.PresetAudioAAC, ""},
	} {
		f, err := realInspect(t, cfg, c.name, c.preset)
		got := ""
		if err != nil {
			got = codeOf(err)
		}
		if got != c.want {
			t.Errorf("%s under %s: %q, want %q", c.name, c.preset, got, c.want)
			continue
		}
		if err != nil {
			continue
		}
		// The encode's decoders, with the allow-list, on the chosen
		// streams only.
		args := ffmpegInputArgs(cfg, recipes[c.name].demuxer)
		if c.preset == media.PresetVideo720p {
			args = append(args, "-map", "0:"+strconv.Itoa(f.VideoIndex))
		}
		if f.AudioIndex >= 0 {
			args = append(args, "-map", "0:"+strconv.Itoa(f.AudioIndex))
		}
		args = append(args, "-f", "null", "-")
		if tail, err := runChild(context.Background(), cfg, cfg.FFmpeg, args, ""); err != nil {
			t.Errorf("%s under %s: decoding the chosen streams: %v %q", c.name, c.preset, err, tail)
		}
	}
	// Mapping the cover art: its decoder is not on the allow-list.
	makeSource(t, cfg, "mp3-cover-art")
	args := append(ffmpegInputArgs(cfg, "mp3"), "-map", "0:1", "-frames:v", "1", "-f", "null", "-")
	tail, err := runChild(context.Background(), cfg, cfg.FFmpeg, args, "")
	if codeOf(err) != media.CodeUnreadable || !bytes.Contains(tail, []byte("not on whitelist")) {
		t.Errorf("decoding the cover art: %s, %q; want the allow-list to refuse it", codeOf(err), tail)
	}
}

// TestRealAudioIgnoresVideo (Astra P2, Fable): a Matroska written to a
// pipe has no header duration; its video lasts 1 s and its audio 3 s.
// audio-aac times the audio's packets, video-720p the video's.
func TestRealAudioIgnoresVideo(t *testing.T) {
	cfg := realConfig(t)
	for _, c := range []struct {
		preset     string
		lo, hi     int64
		streamName string
	}{
		{media.PresetAudioAAC, 2990, 3100, "audio"},
		{media.PresetVideo720p, 990, 1100, "video"},
	} {
		makeSource(t, cfg, "av-no-duration")
		j, _ := realProbeOutput(t, cfg, "matroska", -1)
		if bytes.Contains(j, []byte(`"duration"`)) {
			t.Fatalf("the source has a header duration: %s", j)
		}
		f, err := probe(context.Background(), cfg, "matroska", c.preset)
		if err != nil {
			t.Fatalf("%s: %v", c.preset, err)
		}
		if f.DurationMS < c.lo || f.DurationMS > c.hi {
			t.Errorf("%s: DurationMS %d, want the %s's, %d..%d", c.preset, f.DurationMS, c.streamName, c.lo, c.hi)
		}
	}
}

// TestRealPacketSideData (Astra P2, Fable I2): the last packet of an
// Opus WebM carries side data, and ffprobe ends its CSV line with an
// extra field; the packet pass still reads it.
func TestRealPacketSideData(t *testing.T) {
	cfg := realConfig(t)
	makeSource(t, cfg, "chrome-webm-opus")
	_, c := realProbeOutput(t, cfg, "matroska", 0)
	lines := strings.Split(strings.TrimSpace(string(c)), "\n")
	last := lines[len(lines)-1]
	if strings.Count(last, ",") < 2 {
		t.Fatalf("the last packet line %q has no extra field: the fixture no longer tests it", last)
	}
	f, err := probe(context.Background(), cfg, "matroska", media.PresetAudioAAC)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(last, ",")
	pts, _ := parseMicros(fields[0])
	dur, _ := parseMicros(fields[1])
	if want := microsToMS(pts + dur); f.DurationMS != want {
		t.Errorf("DurationMS %d, want %d from the last line %q", f.DurationMS, want, last)
	}
}

// TestRealPixelBounds: -max_pixels is accepted by ffprobe and ffmpeg. A
// portrait 2160x3840, which check accepts, decodes under
// maxDecodePixels but not under media.MaxPixels (its aligned size is
// 2176x3840); 4096x2304 probes and is source_dimensions; a frame over
// maxDecodePixels is refused by the decoders, so it is unreadable.
func TestRealPixelBounds(t *testing.T) {
	cfg := realConfig(t)
	if _, err := realInspect(t, cfg, "uhd-portrait", media.PresetVideo720p); err != nil {
		t.Errorf("portrait 2160x3840: %v", err)
	}
	decode := func(maxPixels int) error {
		args := ffmpegInputArgs(cfg, "mov")
		for i, a := range args {
			if a == "-max_pixels" {
				args[i+1] = strconv.Itoa(maxPixels)
			}
		}
		_, err := runChild(context.Background(), cfg, cfg.FFmpeg, append(args, "-map", "0:0", "-f", "null", "-"), "")
		return err
	}
	if err := decode(maxDecodePixels); err != nil {
		t.Errorf("portrait 2160x3840 under maxDecodePixels: %v", err)
	}
	if err := decode(media.MaxPixels); err == nil {
		t.Errorf("portrait 2160x3840 decoded under -max_pixels %d: maxDecodePixels may not need its headroom", media.MaxPixels)
	}
	if _, err := realInspect(t, cfg, "over-pixels", media.PresetVideo720p); codeOf(err) != media.CodeSourceDimensions {
		t.Errorf("4096x2304: %s, want source_dimensions", codeOf(err))
	}
	if _, err := realInspect(t, cfg, "over-decoders", media.PresetVideo720p); codeOf(err) != media.CodeUnreadable {
		t.Errorf("4352x4352: %s, want unreadable", codeOf(err))
	}
}

// TestRealLocationTagNeverLogged (preflight F19): a file with a
// location, a title and a comment. Probing it and decoding it at
// -loglevel error put none of them on stderr; the probe's answer
// (-show_entries) carries none of them into memory; a failing probe's
// log line carries none of them.
func TestRealLocationTagNeverLogged(t *testing.T) {
	cfg := realConfig(t)
	var logs []string
	cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	secrets := []string{"48.8584", "002.2945", "TITLE-SECRET", "COMMENT-SECRET"}
	leaks := func(where string, b []byte) {
		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s holds %q: %q", where, s, b)
			}
		}
	}
	for _, name := range []string{"location", "iphone-hevc-hlg-portrait"} {
		makeSource(t, cfg, name)
		var out bytes.Buffer
		tail, err := runChildTo(context.Background(), cfg, cfg.FFprobe, probeArgs(cfg, "mov", "-show_entries", probeEntries, "-of", "json"), "", &out)
		if err != nil {
			t.Fatal(err)
		}
		leaks(name+": ffprobe's answer", out.Bytes())
		leaks(name+": ffprobe's stderr", tail)
		tail, err = runChild(context.Background(), cfg, cfg.FFmpeg, append(ffmpegInputArgs(cfg, "mov"), "-map", "0:0", "-f", "null", "-"), "")
		if err != nil {
			t.Fatal(err)
		}
		leaks(name+": ffmpeg's stderr", tail)
		if _, err := probe(context.Background(), cfg, "mov", media.PresetVideo720p); err != nil {
			t.Fatal(err)
		}
		// A probe that fails: the wrong demuxer forced.
		if _, err := probe(context.Background(), cfg, "matroska", media.PresetVideo720p); codeOf(err) != media.CodeUnreadable {
			t.Errorf("%s as matroska: %s", name, codeOf(err))
		}
	}
	leaks("the log", []byte(strings.Join(logs, "\n")))
	if len(logs) == 0 {
		t.Error("the failing probes logged nothing: the log was not tested")
	}
}

// TestRealOptions: ffprobe refuses -nostats (so probeArgs has none) and
// ffmpeg takes it; both take -enable_drefs, -max_pixels and the
// protocol allow-list (every mov run above).
func TestRealOptions(t *testing.T) {
	cfg := realConfig(t)
	makeSource(t, cfg, "location")
	args := append([]string{"-nostats"}, probeArgs(cfg, "mov", "-show_entries", "format=duration", "-of", "json")...)
	tail, err := runChild(context.Background(), cfg, cfg.FFprobe, args, "")
	if codeOf(err) != media.CodeUnreadable || !bytes.Contains(tail, []byte("nostats")) {
		t.Errorf("ffprobe -nostats: %s %q; want it refused", codeOf(err), tail)
	}
	if _, err := runChild(context.Background(), cfg, cfg.FFmpeg, append(ffmpegInputArgs(cfg, "mov"), "-map", "0:0", "-f", "null", "-"), ""); err != nil {
		t.Errorf("ffmpeg with -nostats, -enable_drefs, -max_pixels: %v", err)
	}
}
