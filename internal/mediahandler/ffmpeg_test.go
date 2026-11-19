package mediahandler

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// TestTargetSizeTable: the output box is 1280x720 or 720x1280, never
// upscaled, the rotation applied first, integer arithmetic, each side
// even and at least 2 (plan 3 Task 4's table).
func TestTargetSizeTable(t *testing.T) {
	for _, c := range []struct{ w, h, rot, ow, oh int }{
		{1920, 1080, 0, 1280, 720},
		{1080, 1920, 0, 720, 1280},
		{1920, 1080, -90, 720, 1280},
		{1920, 1080, 90, 720, 1280},
		{1920, 1080, 180, 1280, 720},
		{640, 360, 0, 640, 360},
		{640, 360, -90, 360, 640},
		// 1281·720 = 922,320 < 721·1280 = 922,880: height-limited,
		// 1281·720/721 = 1279, rounded down to even.
		{1281, 721, 0, 1278, 720},
		{3840, 2160, 0, 1280, 720},
		// Portrait box 720x1280: 1000·1280 < 3000·720, height-limited,
		// 1000·1280/3000 = 426.
		{1000, 3000, 0, 426, 1280},
		{4000, 2, 0, 1280, 2},
		{2, 4000, 0, 2, 1280},
		// Square: the landscape box, height-limited.
		{1000, 1000, 0, 720, 720},
		// Odd sides inside the box: rounded down to even.
		{641, 361, 0, 640, 360},
		{1, 1, 0, 2, 2},
		// Exactly the box, and one pixel over it on each side.
		{1280, 720, 0, 1280, 720},
		{1281, 720, 0, 1280, 718},
		{1280, 721, 0, 1278, 720},
		// The largest sources check admits.
		{4096, 2025, 0, 1280, 632},
		{2160, 3840, 0, 720, 1280},
	} {
		ow, oh := targetSize(c.w, c.h, c.rot)
		if ow != c.ow || oh != c.oh {
			t.Errorf("%dx%d rotation %d: %dx%d, want %dx%d", c.w, c.h, c.rot, ow, oh, c.ow, c.oh)
		}
	}
}

// TestTargetSizeProperties: over a sweep of sizes, the output fits its
// box, is never larger than the (rotated) source, keeps the aspect
// within a pixel and a half of rounding, and is even.
func TestTargetSizeProperties(t *testing.T) {
	for w := 1; w <= 4096; w += 37 {
		for h := 1; h <= 4096; h += 41 {
			ow, oh := targetSize(w, h, 0)
			bw, bh := 1280, 720
			if w < h {
				bw, bh = 720, 1280
			}
			if ow%2 != 0 || oh%2 != 0 || ow < 2 || oh < 2 || ow > bw || oh > bh {
				t.Fatalf("%dx%d: %dx%d", w, h, ow, oh)
			}
			if ow > max(w, 2) || oh > max(h, 2) {
				t.Fatalf("%dx%d: upscaled to %dx%d", w, h, ow, oh)
			}
			if w >= 64 && h >= 64 {
				// ow/oh against w/h, in the output's pixels.
				if d := math.Abs(float64(ow) - float64(oh)*float64(w)/float64(h)); d > 2 && math.Abs(float64(oh)-float64(ow)*float64(h)/float64(w)) > 2 {
					t.Fatalf("%dx%d: %dx%d loses the aspect", w, h, ow, oh)
				}
			}
		}
	}
}

// videoPayload is a video-720p payload granting grantedMS.
func videoPayload(grantedMS int64) media.Payload {
	l := limitsFor(media.PresetVideo720p)
	l.GrantedMS = grantedMS
	return media.Payload{Preset: media.PresetVideo720p, Limits: l}
}

// inputPrefix is every encode's arguments up to the input, for the
// scratch /scratch: ffmpegInputArgs, written out.
func inputPrefix(demuxer string) []string {
	args := []string{"-hide_banner", "-nostats", "-loglevel", "error", "-nostdin", "-protocol_whitelist", "file", "-f", demuxer}
	if demuxer == "mov" {
		args = append(args, "-enable_drefs", "0")
	}
	return append(args, "-max_pixels", "16777216", "-codec_whitelist", codecWhitelist, "-i", "/scratch/in/source")
}

// TestVideoArgsSDRLandscape: the exact arguments for a 1080p H.264 with
// audio, 60 s long, granted 61.5 s: the video padded with its last
// frame and cut at the probed 60 s, the audio padded with silence to
// it (fix 1).
func TestVideoArgsSDRLandscape(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	f := goodVideo() // 1920x1080 h264, audio at 1
	got := videoArgs(cfg, f, videoPayload(61500), "mov")
	want := append(inputPrefix("mov"),
		"-map", "0:0", "-map", "0:1",
		"-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", "61.500",
		"-vf", "scale=1280:720:flags=bicubic,setsar=1,format=yuv420p,tpad=stop_mode=clone:stop=-1,trim=end=60.000",
		"-c:v", "libx264", "-profile:v", "high", "-preset", "veryfast", "-crf", "23",
		"-maxrate", "2500k", "-bufsize", "5000k", "-pix_fmt", "yuv420p", "-fpsmax", "30",
		"-force_key_frames", "expr:gte(t,n_forced*2)", "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "128k", "-ac", "2", "-ar", "48000", "-af", "aresample=async=1:first_pts=0,apad=whole_dur=60.000",
		"-f", "mp4", "-movflags", "+frag_keyframe+empty_moov+default_base_moof+skip_trailer",
		"-min_frag_duration", "4000000", "/scratch/out/video.mp4")
	if !slices.Equal(got, want) {
		t.Errorf("videoArgs:\n got %q\nwant %q", got, want)
	}
	// Every path is under cfg.Scratch (F21).
	other := videoArgs(Config{Scratch: "/elsewhere"}, f, videoPayload(61500), "mov")
	if strings.Contains(strings.Join(other, " "), "/scratch") {
		t.Errorf("a path outside cfg.Scratch: %q", other)
	}
}

// TestVideoArgsPortraitHDR (Review Focus 1): an iPhone portrait clip,
// HEVC HLG with a -90 rotation, and a Dolby Vision 8.4 one. Both get a
// 720x1280 output with the tone map, the video and the poster alike.
func TestVideoArgsPortraitHDR(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	hdr := "scale=720:1280:flags=bicubic,setsar=1,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709," +
		"tonemap=tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p"
	for _, name := range []string{"iphone-hevc-hlg-portrait", "dolby-vision-8-4"} {
		f, err := parseProbe(fixture(t, name), media.PresetVideo720p)
		if err != nil {
			t.Fatal(err)
		}
		if !f.HDR || (f.Rotation != -90 && f.Rotation != 90) {
			t.Fatalf("%s: the fixture is not a rotated HDR portrait: %+v", name, f)
		}
		if f.AudioIndex < 0 {
			t.Fatalf("%s: the fixture has no audio", name)
		}
		for what, c := range map[string]struct {
			args []string
			want string
		}{
			"video":  {videoArgs(cfg, f, videoPayload(60000), "mov"), hdr + ",tpad=stop_mode=clone:stop=-1,trim=end=" + msSeconds(f.DurationMS)},
			"poster": {posterArgs(cfg, f, videoPayload(60000), "mov"), hdr},
		} {
			if vf := argAfter(c.args, "-vf"); vf != c.want {
				t.Errorf("%s %s: -vf %q, want %q", name, what, vf, c.want)
			}
		}
	}
	// An SDR portrait source (1080x1920, no rotation) has no tone map.
	f := goodVideo()
	f.Width, f.Height = 1080, 1920
	if vf := argAfter(posterArgs(cfg, f, videoPayload(60000), "mov"), "-vf"); vf != "scale=720:1280:flags=bicubic,setsar=1,format=yuv420p" {
		t.Errorf("SDR portrait: -vf %q", vf)
	}
}

// argAfter is the argument after the last flag in args, "" if none.
func argAfter(args []string, flag string) string {
	for i := len(args) - 2; i >= 0; i-- {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// TestVideoWithoutAudio (Review Focus 5): a source with no audio maps
// the video alone and asks for no audio; the real ffmpeg's file from
// those arguments (testdata/fmp4/video-noaudio.mp4) is one track and
// yields a valid playlist.
func TestVideoWithoutAudio(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	f := goodVideo()
	f.AudioIndex, f.AudioCodec, f.Channels = -1, "", 0
	args := videoArgs(cfg, f, videoPayload(60000), "mov")
	joined := strings.Join(args, " ")
	if strings.Count(joined, "-map ") != 1 || !strings.Contains(joined, "-map 0:0 ") {
		t.Errorf("maps: %q", args)
	}
	if !slices.Contains(args, "-an") || slices.Contains(args, "-c:a") || slices.Contains(args, "-af") || slices.Contains(args, "-shortest") {
		t.Errorf("audio options: %q", args)
	}
	// Nothing to cover: the video is not padded.
	if vf := argAfter(args, "-vf"); vf != "scale=1280:720:flags=bicubic,setsar=1,format=yuv420p" {
		t.Errorf("-vf %q", vf)
	}
	b := readFixture(t, "video-noaudio.mp4")
	initLen, frags, durationMS, err := readFMP4(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(b[:initLen], []byte("trak")); n != 1 {
		t.Errorf("%d tracks, want 1", n)
	}
	var pl bytes.Buffer
	if err := writePlaylist(&pl, "video.mp4", initLen, frags); err != nil {
		t.Fatal(err)
	}
	checkPlaylist(t, pl.String(), "video.mp4", initLen, int64(len(b)), durationMS)
}

// TestPosterTime: 1 s in, or the midpoint of a source under 2 s.
func TestPosterTime(t *testing.T) {
	for _, c := range []struct {
		ms   int64
		want string
	}{
		{5000, "1.000"}, {1500, "0.750"}, {2000, "1.000"}, {1999, "0.999"}, {1, "0.000"}, {0, "0.000"}, {7200000, "1.000"},
	} {
		if got := msSeconds(posterTime(c.ms)); got != c.want {
			t.Errorf("%d ms: %s, want %s", c.ms, got, c.want)
		}
		f := goodVideo()
		f.DurationMS = c.ms
		if got := argAfter(posterArgs(Config{Scratch: "/scratch"}, f, videoPayload(7200000), "mov"), "-ss"); got != c.want {
			t.Errorf("%d ms: posterArgs -ss %s, want %s", c.ms, got, c.want)
		}
	}
}

// TestPosterArgs: the exact poster arguments; -ss is an input option,
// just before -i.
func TestPosterArgs(t *testing.T) {
	f := goodVideo()
	f.DurationMS = 1500
	got := posterArgs(Config{Scratch: "/scratch"}, f, videoPayload(1500), "matroska")
	in := inputPrefix("matroska")
	want := slices.Concat(in[:len(in)-2], []string{"-ss", "0.750"}, in[len(in)-2:], []string{
		"-map", "0:0", "-an", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", "1.500",
		"-vf", "scale=1280:720:flags=bicubic,setsar=1,format=yuv420p", "-frames:v", "1", "-q:v", "3",
		"-f", "image2", "-update", "1", "/scratch/out/poster.jpg"})
	if !slices.Equal(got, want) {
		t.Errorf("posterArgs:\n got %q\nwant %q", got, want)
	}
}

// TestAudioArgsMonoAndStereo: mono 64k for a mono source; stereo 128k
// for stereo, 5.1 or an unknown channel count; the gain with two
// decimals, and none when it is not a finite number.
func TestAudioArgsMonoAndStereo(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	p.Limits.GrantedMS = 7200000
	f := probeFacts{VideoIndex: -1, AudioIndex: 2, AudioCodec: "flac", Channels: 1, DurationMS: 5000}
	want := append(inputPrefix("matroska"),
		"-map", "0:2", "-vn", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", "7200.000",
		"-af", "aformat=channel_layouts=mono:sample_rates=48000:sample_fmts=fltp,volume=-3.25dB",
		"-c:a", "aac", "-b:a", "64k",
		"-f", "mp4", "-movflags", "+empty_moov+default_base_moof+skip_trailer", "-frag_duration", "4000000",
		"/scratch/out/audio.mp4")
	if got := audioArgs(cfg, f, p, "matroska", -3.25); !slices.Equal(got, want) {
		t.Errorf("mono:\n got %q\nwant %q", got, want)
	}
	for _, ch := range []int{2, 6, 0} {
		f.Channels = ch
		got := audioArgs(cfg, f, p, "matroska", 1)
		if af := argAfter(got, "-af"); af != "aformat=channel_layouts=stereo:sample_rates=48000:sample_fmts=fltp,volume=1.00dB" {
			t.Errorf("%d channels: -af %q", ch, af)
		}
		if br := argAfter(got, "-b:a"); br != "128k" {
			t.Errorf("%d channels: -b:a %q", ch, br)
		}
	}
	for _, g := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if af := argAfter(audioArgs(cfg, f, p, "matroska", g), "-af"); !strings.HasSuffix(af, ",volume=0.00dB") {
			t.Errorf("gain %v: -af %q", g, af)
		}
	}
}

// TestPlaylistGolden: the exact playlist for three fragments.
func TestPlaylistGolden(t *testing.T) {
	frags := []fragment{
		{Offset: 1276, Length: 196386, DurationS: 4},
		{Offset: 197662, Length: 204818, DurationS: 4.0213333},
		{Offset: 402480, Length: 51611, DurationS: 0.9995},
	}
	var b bytes.Buffer
	if err := writePlaylist(&b, "video.mp4", 1276, frags); err != nil {
		t.Fatal(err)
	}
	want := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:5
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-MAP:URI="video.mp4",BYTERANGE="1276@0"
#EXTINF:4.000,
#EXT-X-BYTERANGE:196386@1276
video.mp4
#EXTINF:4.021,
#EXT-X-BYTERANGE:204818@197662
video.mp4
#EXTINF:1.000,
#EXT-X-BYTERANGE:51611@402480
video.mp4
#EXT-X-ENDLIST
`
	if b.String() != want {
		t.Errorf("playlist:\n%s\nwant:\n%s", b.String(), want)
	}
	// Whole 4 s fragments: the target is 4.
	b.Reset()
	if err := writePlaylist(&b, "audio.mp4", 700, []fragment{{700, 10, 4}, {710, 10, 4}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "#EXT-X-TARGETDURATION:4\n") {
		t.Errorf("target for 4 s fragments:\n%s", b.String())
	}
}

// TestPlaylistRefuses: a name that could break a line or the URI, and
// fragments readFMP4 never answers.
func TestPlaylistRefuses(t *testing.T) {
	ok := []fragment{{Offset: 100, Length: 10, DurationS: 4}}
	for name, c := range map[string]struct {
		name    string
		initLen int64
		frags   []fragment
	}{
		"quote":             {`a".mp4`, 100, ok},
		"newline":           {"a\n#EXT-X-ENDLIST\nb.mp4", 100, ok},
		"slash":             {"../video.mp4", 100, ok},
		"dot first":         {".mp4", 100, ok},
		"empty name":        {"", 100, ok},
		"no header":         {"v.mp4", 0, ok},
		"no fragment":       {"v.mp4", 100, nil},
		"before the header": {"v.mp4", 101, ok},
		"no length":         {"v.mp4", 100, []fragment{{100, 0, 4}}},
		"no duration":       {"v.mp4", 100, []fragment{{100, 10, 0}}},
		"negative duration": {"v.mp4", 100, []fragment{{100, 10, -1}}},
		"NaN duration":      {"v.mp4", 100, []fragment{{100, 10, math.NaN()}}},
		"infinite duration": {"v.mp4", 100, []fragment{{100, 10, math.Inf(1)}}},
	} {
		var b bytes.Buffer
		if err := writePlaylist(&b, c.name, c.initLen, c.frags); err == nil || b.Len() != 0 {
			t.Errorf("%s: %v, wrote %d bytes", name, err, b.Len())
		}
	}
}

// checkPlaylist parses a playlist writePlaylist wrote and checks it
// against the file it names: the header, the map, byte ranges that are
// contiguous from the map's end to the file's, durations that sum to
// durationMS within a millisecond and round to at most the target.
func checkPlaylist(t *testing.T, pl, name string, initLen, size, durationMS int64) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(pl, "\n"), "\n")
	head := []string{"#EXTM3U", "#EXT-X-VERSION:7", "", "#EXT-X-PLAYLIST-TYPE:VOD", "#EXT-X-INDEPENDENT-SEGMENTS",
		`#EXT-X-MAP:URI="` + name + `",BYTERANGE="` + itoa(initLen) + `@0"`}
	if len(lines) < len(head)+4 || lines[len(lines)-1] != "#EXT-X-ENDLIST" {
		t.Fatalf("playlist:\n%s", pl)
	}
	var target int64
	for i, h := range head {
		if i == 2 {
			if !strings.HasPrefix(lines[2], "#EXT-X-TARGETDURATION:") {
				t.Fatalf("line 3: %q", lines[2])
			}
			target = atoi(t, strings.TrimPrefix(lines[2], "#EXT-X-TARGETDURATION:"))
			continue
		}
		if lines[i] != h {
			t.Errorf("line %d: %q, want %q", i+1, lines[i], h)
		}
	}
	body := lines[len(head) : len(lines)-1]
	if len(body)%3 != 0 {
		t.Fatalf("entries are not three lines each:\n%s", pl)
	}
	at, total := initLen, 0.0
	for i := 0; i < len(body); i += 3 {
		d := strings.TrimSuffix(strings.TrimPrefix(body[i], "#EXTINF:"), ",")
		secs := parseFloat(t, d)
		if math.Round(secs) > float64(target) {
			t.Errorf("EXTINF %s rounds past the target %d", d, target)
		}
		total += secs
		length, off, ok := strings.Cut(strings.TrimPrefix(body[i+1], "#EXT-X-BYTERANGE:"), "@")
		if !ok || atoi(t, off) != at || body[i+2] != name {
			t.Errorf("entry %d: %q %q at %d", i/3, body[i+1], body[i+2], at)
		}
		at += atoi(t, length)
	}
	if at != size {
		t.Errorf("the ranges end at %d, the file at %d", at, size)
	}
	if math.Abs(total*1000-float64(durationMS)) > 1+float64(len(body)/3)*0.5 {
		t.Errorf("EXTINF sum %.3f s, duration %d ms", total, durationMS)
	}
}

// TestPackageOutput: the playlist is written beside the media file, a
// new file; the duration is readFMP4's, clamped to the grant (F15:
// audio.mp4's fragments sum to 9.022 s under a 9 s grant); a file with
// no fragment is unreadable; a missing file, a symlink, a directory, a
// broken file or an existing playlist is engine_failed, and writes no
// playlist.
func TestPackageOutput(t *testing.T) {
	setup := func(t *testing.T) Config {
		cfg := Config{Scratch: t.TempDir(), Logf: t.Logf}
		if err := prepareScratch(cfg.Scratch); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	audio := readFixture(t, "audio.mp4")
	boxes := topBoxes(t, audio)
	initLen := boxes[1].off + boxes[1].size
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: media.JobLimits{GrantedMS: 9000}}
	for _, c := range []struct {
		granted, want int64
	}{{9000, 9000}, {9021, 9021}, {9022, 9022}, {60000, 9022}} {
		cfg := setup(t)
		if err := os.WriteFile(outPath(cfg, "audio.mp4"), audio, 0o600); err != nil {
			t.Fatal(err)
		}
		p.Limits.GrantedMS = c.granted
		got, err := packageOutput(cfg, p, "audio.mp4", "audio.m3u8")
		if err != nil || got != c.want {
			t.Errorf("granted %d: %d, %v; want %d", c.granted, got, err, c.want)
			continue
		}
		pl, err := os.ReadFile(outPath(cfg, "audio.m3u8"))
		if err != nil {
			t.Fatal(err)
		}
		checkPlaylist(t, string(pl), "audio.mp4", initLen, int64(len(audio)), 9022)
		if fi, err := os.Stat(outPath(cfg, "audio.m3u8")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("playlist mode: %v %v", fi.Mode(), err)
		}
		// A second run finds the playlist there and refuses it.
		if _, err := packageOutput(cfg, p, "audio.mp4", "audio.m3u8"); codeOf(err) != media.CodeEngineFailed {
			t.Errorf("an existing playlist: %s", codeOf(err))
		}
	}
	for name, make := range map[string]func(cfg Config) error{
		"missing": func(Config) error { return nil },
		"symlink": func(cfg Config) error { return os.Symlink("/etc/passwd", outPath(cfg, "audio.mp4")) },
		// A link to a good copy beside it, inside the directory.
		"symlink to a sibling": func(cfg Config) error {
			if err := os.WriteFile(outPath(cfg, "copy.mp4"), audio, 0o600); err != nil {
				return err
			}
			return os.Symlink("copy.mp4", outPath(cfg, "audio.mp4"))
		},
		"directory": func(cfg Config) error { return os.Mkdir(outPath(cfg, "audio.mp4"), 0o700) },
		"broken":    func(cfg Config) error { return os.WriteFile(outPath(cfg, "audio.mp4"), audio[:len(audio)-1], 0o600) },
	} {
		cfg := setup(t)
		if err := make(cfg); err != nil {
			t.Fatal(err)
		}
		if _, err := packageOutput(cfg, p, "audio.mp4", "audio.m3u8"); codeOf(err) != media.CodeEngineFailed {
			t.Errorf("%s: %s, want engine_failed", name, codeOf(err))
		}
		if _, err := os.Lstat(outPath(cfg, "audio.m3u8")); !os.IsNotExist(err) {
			t.Errorf("%s: a playlist was written", name)
		}
	}
	cfg := setup(t)
	if err := os.WriteFile(outPath(cfg, "audio.mp4"), audio[:boxes[2].off], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := packageOutput(cfg, p, "audio.mp4", "audio.m3u8"); codeOf(err) != media.CodeUnreadable {
		t.Errorf("no fragment: %s, want unreadable", codeOf(err))
	}
}

// TestOutputSizeAppliesSAR (fix 1): the output is sized from the
// display size, the sample aspect ratio applied to the width, then
// rotated; the filter scales to it with square pixels.
func TestOutputSizeAppliesSAR(t *testing.T) {
	for _, c := range []struct {
		w, h, num, den, rot int
		ow, oh              int
	}{
		{720, 480, 0, 0, 0, 720, 480},      // none: square
		{720, 480, 1, 1, 0, 720, 480},      // square
		{720, 480, 4, 3, 0, 960, 480},      // anamorphic, inside the box
		{720, 576, 64, 45, 0, 1024, 576},   // PAL 16:9
		{1440, 1080, 4, 3, 0, 1280, 720},   // HDV: 1920x1080 shown
		{720, 480, 4, 3, -90, 480, 960},    // then rotated
		{720, 480, 8, 9, 0, 640, 480},      // narrow pixels
		{1920, 1080, 65536, 1, 0, 1280, 2}, // the largest ratio taken
	} {
		f := probeFacts{Width: c.w, Height: c.h, SARNum: c.num, SARDen: c.den, Rotation: c.rot}
		if ow, oh := outputSize(f); ow != c.ow || oh != c.oh {
			t.Errorf("%dx%d SAR %d:%d rotation %d: %dx%d, want %dx%d", c.w, c.h, c.num, c.den, c.rot, ow, oh, c.ow, c.oh)
		}
		want := fmt.Sprintf("scale=%d:%d:flags=bicubic,setsar=1,format=yuv420p", c.ow, c.oh)
		if vf := videoFilter(f); vf != want {
			t.Errorf("%dx%d SAR %d:%d: %q, want %q", c.w, c.h, c.num, c.den, vf, want)
		}
	}
}

// TestParseSAR: a ratio of positive terms up to 2^16; none, zero or
// larger terms are square; anything else is an error.
func TestParseSAR(t *testing.T) {
	for _, c := range []struct {
		s        string
		num, den int
		err      bool
	}{
		{"", 0, 0, false}, {"N/A", 0, 0, false}, {"0:1", 0, 0, false}, {"1:0", 0, 0, false},
		{"1:1", 1, 1, false}, {"4:3", 4, 3, false}, {"65536:1", 65536, 1, false}, {"65537:1", 0, 0, false},
		{"1:65537", 0, 0, false}, {"4/3", 0, 0, true}, {"-4:3", 0, 0, true}, {"a:b", 0, 0, true},
	} {
		num, den, err := parseSAR(c.s)
		if num != c.num || den != c.den || (err != nil) != c.err {
			t.Errorf("%q: %d:%d %v", c.s, num, den, err)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func atoi(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return n
}

func parseFloat(t *testing.T, s string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return v
}
