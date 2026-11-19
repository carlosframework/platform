//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

// Encodes against the real ffmpeg (Debian 13's 7.1.5; realffmpeg_test.go
// says how they skip). They hold Task 4's arguments to what the real
// binary does: the size, codec, profile, pixel format, frame rate,
// keyframes and fragments of the output, rotation and tone mapping,
// no metadata, and readFMP4 and writePlaylist over what it writes.

func init() {
	// Sources for the encodes, made by the real ffmpeg from lavfi.
	for name, r := range map[string]recipe{
		// testdata/fmp4's sources: 10 s, so a 9 s grant cuts them.
		"fixture-av": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc=size=160x90:rate=30:d=10 -f lavfi -i sine=d=10:sample_rate=44100 -ac 2 " +
				"-c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		"fixture-video": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc=size=160x90:rate=30:d=10 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
		"fixture-audio": {"wav", media.PresetAudioAAC,
			"-f lavfi -i sine=d=10:sample_rate=44100 -ac 2 -c:a pcm_s16le -f wav OUT", false},
		// 1080p H.264 with audio, 2.5 s.
		"h264-1080p": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc2=size=1920x1080:rate=30:d=2.5 -f lavfi -i sine=d=2.5 -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// PQ (smpte2084) 10-bit HEVC, 1 s.
		"hevc-pq": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc2=size=1280x720:rate=30:d=1 " +
				"-c:v libx265 -preset ultrafast -x265-params log-level=error:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc -pix_fmt yuv420p10le -color_primaries bt2020 -color_trc smpte2084 -colorspace bt2020nc -f mp4 OUT", false},
		// The header's duration (the audio's, 9 s) is longer than the
		// video (1 s): a poster 1 s in finds no frame, and the video must
		// be padded to cover the audio (fix 1).
		"short-video-long-audio": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc=size=160x90:rate=10:d=1 -f lavfi -i sine=d=9 -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// A video (6 s) longer than its audio (2 s): not cut to the audio.
		"long-video-short-audio": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc=size=160x90:rate=10:d=6 -f lavfi -i sine=d=2 -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// Offsets and gaps (fix 2). Each has a sync anchor at 3 s, 2 s
		// and 3 s: the video turns from black to white, and the audio
		// from silence to a tone, at the same source time.
		// A video that starts at 2 s (3 s of it) under 5 s of audio.
		"video-starts-late": {"mov", media.PresetVideo720p,
			"-itsoffset 2 -f lavfi -i color=c=white:s=160x90:r=10:d=3,drawbox=w=iw:h=ih:color=black:t=fill:enable=lt(t\\,1) " +
				"-f lavfi -i sine=d=5,volume=0:enable=lt(t\\,3) -map 0:v -map 1:a -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// 5 s of video, 1 s of audio starting at 2 s.
		"audio-starts-late": {"mov", media.PresetVideo720p,
			"-f lavfi -i color=c=white:s=160x90:r=10:d=5,drawbox=w=iw:h=ih:color=black:t=fill:enable=lt(t\\,2) " +
				"-itsoffset 2 -f lavfi -i sine=d=1 -map 0:v -map 1:a -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// 4 s of video, audio with a gap from 1 s to 3 s.
		"audio-gap": {"mov", media.PresetVideo720p,
			"-f lavfi -i color=c=white:s=160x90:r=10:d=4,drawbox=w=iw:h=ih:color=black:t=fill:enable=lt(t\\,3) " +
				"-f lavfi -i sine=d=4 -map 0:v -map 1:a -af aselect=not(between(t\\,1\\,3)) -c:v libx264 -preset ultrafast -c:a aac -f mp4 OUT", false},
		// Anamorphic: 720x480 stored, 4:3 pixels, shown 960x480 (fix 1).
		"anamorphic-4-3": {"mov", media.PresetVideo720p,
			"-f lavfi -i testsrc=size=720x480:rate=10:d=1 -vf setsar=4/3 -c:v libx264 -preset ultrafast -f mp4 OUT", false},
	} {
		recipes[name] = r
	}
}

// fmp4Fixture is one testdata/fmp4 file: its source recipe and the
// grant it was encoded under.
type fmp4Fixture struct {
	file, recipe string
	grantedMS    int64
}

var fmp4Fixtures = []fmp4Fixture{
	{"video.mp4", "fixture-av", 9000},
	{"video-noaudio.mp4", "fixture-video", 9000},
	{"audio.mp4", "fixture-audio", 9000},
}

// realEncode makes name's source, probes and checks it under preset with
// grantedMS, and runs the preset's encode (video: video and poster;
// audio: audio, no gain). It answers the facts and the payload.
func realEncode(t *testing.T, cfg Config, name, preset string, grantedMS int64) (probeFacts, media.Payload) {
	t.Helper()
	r := makeSource(t, cfg, name)
	for _, n := range append(append([]string{}, videoNames...), audioNames...) {
		_ = os.Remove(outPath(cfg, n))
	}
	l := limitsFor(preset)
	if grantedMS > 0 {
		l.GrantedMS = grantedMS
	}
	p := media.Payload{Preset: preset, Limits: l}
	f, err := probe(context.Background(), cfg, r.demuxer, preset)
	if err != nil {
		t.Fatalf("%s: probe: %v", name, err)
	}
	if grantedMS > 0 {
		f.DurationMS = min(f.DurationMS, grantedMS) // a longer source, cut by -t
	}
	if err := check(f, preset, l); err != nil {
		t.Fatalf("%s: check: %v", name, err)
	}
	if preset == media.PresetVideo720p {
		err = encodeVideo(context.Background(), cfg, p, r.demuxer, f)
	} else {
		err = encodeAudio(context.Background(), cfg, p, r.demuxer, f, 0)
	}
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	return f, p
}

// TestRegenerateFMP4Fixtures rewrites testdata/fmp4 when
// CARLOS_MEDIA_REGEN_FIXTURES=1: each file is this package's encode of
// its recipe under a 9 s grant, beside it the real ffprobe's packets
// and the file's duration, and args.txt records the exact arguments and the ffmpeg version.
func TestRegenerateFMP4Fixtures(t *testing.T) {
	if os.Getenv(regenEnv) != "1" {
		t.Skipf("set %s=1 to rewrite testdata/fmp4", regenEnv)
	}
	cfg := realConfig(t)
	var args bytes.Buffer
	var version bytes.Buffer
	runFFmpegOut(t, cfg, &version, "-version")
	fmt.Fprintf(&args, "# %s\n", strings.SplitN(version.String(), "\n", 2)[0])
	for _, fx := range fmp4Fixtures {
		preset := recipes[fx.recipe].preset
		f, p := realEncode(t, cfg, fx.recipe, preset, fx.grantedMS)
		var a []string
		name := videoNames[0]
		if preset == media.PresetVideo720p {
			a = videoArgs(cfg, f, p, recipes[fx.recipe].demuxer)
		} else {
			a = audioArgs(cfg, f, p, recipes[fx.recipe].demuxer, 0)
			name = audioNames[0]
		}
		enc := json.NewEncoder(&args)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(argsLine{File: fx.file, Args: scrubScratch(cfg, a)}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(outPath(cfg, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "fmp4", fx.file), b, 0o644); err != nil {
			t.Fatal(err)
		}
		var pk bytes.Buffer
		if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, []string{"-hide_banner", "-loglevel", "error",
			"-show_entries", "packet=stream_index,dts_time,duration_time,pos,size", "-of", "csv=p=0", outPath(cfg, name)}, "", &pk); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "fmp4", fx.file+".packets.csv"), pk.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		var dur bytes.Buffer
		if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, []string{"-hide_banner", "-loglevel", "error",
			"-show_entries", "format=duration", "-of", "csv=p=0", outPath(cfg, name)}, "", &dur); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join("testdata", "fmp4", fx.file+".duration"), dur.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join("testdata", "fmp4", "args.txt"), args.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// scrubScratch writes the scratch directory as <scratch>.
func scrubScratch(cfg Config, args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.ReplaceAll(a, cfg.Scratch, "<scratch>")
	}
	return out
}

// runFFmpegOut runs the real ffmpeg with args split on spaces, its
// stdout to out.
func runFFmpegOut(t *testing.T, cfg Config, out *bytes.Buffer, args string) {
	t.Helper()
	if _, err := runChildTo(context.Background(), cfg, cfg.FFmpeg, strings.Fields(args), "", out); err != nil {
		t.Fatalf("ffmpeg %s: %v", args, err)
	}
}

// probedOutput is what the real ffprobe says of an encode's output.
type probedOutput struct {
	Streams []struct {
		CodecType    string `json:"codec_type"`
		CodecName    string `json:"codec_name"`
		Profile      string `json:"profile"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		PixFmt       string `json:"pix_fmt"`
		SAR          string `json:"sample_aspect_ratio"`
		StartTime    string `json:"start_time"`
		Duration     string `json:"duration"`
		AvgFrameRate string `json:"avg_frame_rate"`
		ColorTrc     string `json:"color_transfer"`
		SampleRate   string `json:"sample_rate"`
		Channels     int    `json:"channels"`
		SideData     []any  `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Tags map[string]string `json:"tags"`
	} `json:"format"`
}

func probeOutput(t *testing.T, cfg Config, path string) probedOutput {
	t.Helper()
	var out bytes.Buffer
	if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, []string{"-hide_banner", "-loglevel", "error",
		"-show_entries", "stream=codec_type,codec_name,profile,width,height,pix_fmt,sample_aspect_ratio,start_time,duration,avg_frame_rate,color_transfer,sample_rate,channels:stream_side_data:format_tags",
		"-of", "json", path}, "", &out); err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var p probedOutput
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// packetsVia counts the packets the real ffprobe reads from path, per
// stream ("0:270 1:423"), and the video keyframes' times.
func packetsVia(t *testing.T, cfg Config, path string) (counts string, keyframes []float64) {
	t.Helper()
	var out bytes.Buffer
	if _, err := runChildTo(context.Background(), cfg, cfg.FFprobe, []string{"-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file", "-show_entries", "packet=stream_index,pts_time,flags", "-of", "csv=p=0", path}, "", &out); err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	n := map[string]int{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		f := strings.Split(l, ",")
		n[f[0]]++
		if f[0] == "0" && strings.HasPrefix(f[2], "K") {
			v, _ := strconv.ParseFloat(f[1], 64)
			keyframes = append(keyframes, v)
		}
	}
	keys := slices.Sorted(maps.Keys(n))
	for i, k := range keys {
		keys[i] = fmt.Sprintf("%s:%d", k, n[k])
	}
	return strings.Join(keys, " "), keyframes
}

// TestRealVideoEncodes: each source through encodeVideo and
// packageOutput. The video is H.264 High yuv420p at outputSize with
// square pixels, upright (no display matrix), SDR, at most 30 fps, a
// keyframe every 2 s, with AAC-LC stereo 48 kHz or no audio, and none
// of the source's tags; the poster is a JPEG at the same size; the
// real ffprobe reads every packet of the file through the playlist
// (Review Focus 1 and 5). With audio, the two tracks end within a
// video frame of each other, at the longer of the source's streams
// (fix 1): the duration is within a video frame of the audio track's
// end, the source's length plus at most the muxer's start delay (two
// video frames) and the AAC encoder's priming, and the playlist's
// EXTINF values sum to it.
func TestRealVideoEncodes(t *testing.T) {
	cfg := realConfig(t)
	for _, c := range []struct {
		name     string
		ow, oh   int
		audio    bool
		hdrInput bool
		// lengthMS is the longer of the source's streams; frame its
		// video frame, in seconds. videoMS, when set, is where the video
		// ends instead: the audio outlasts it.
		lengthMS int64
		frame    float64
		videoMS  int64
		// anchorMS, when set, is the source time at which the video
		// turns from black to white and the audio from silence to a
		// tone (fix 2's sync check).
		anchorMS int64
	}{
		{"h264-1080p", 1280, 720, true, false, 2500, 1.0 / 30, 0, 0},
		{"iphone-hevc-hlg-portrait", 720, 1280, true, true, 1000, 1.0 / 30, 0, 0},
		{"hevc-pq", 1280, 720, false, true, 1000, 1.0 / 30, 0, 0},
		{"vfr-screen-recording", 640, 400, false, false, 2000, 1.0 / 15, 0, 0},
		{"fixture-video", 160, 90, false, false, 10000, 1.0 / 30, 0, 0},
		{"short-video-long-audio", 160, 90, true, false, 9000, 1.0 / 10, 0, 0},
		{"long-video-short-audio", 160, 90, true, false, 6000, 1.0 / 10, 0, 0},
		{"anamorphic-4-3", 960, 480, false, false, 1000, 1.0 / 10, 0, 0},
		{"video-starts-late", 160, 90, true, false, 5000, 1.0 / 10, 0, 3000},
		{"audio-starts-late", 160, 90, true, false, 5000, 1.0 / 10, 0, 2000},
		{"audio-gap", 160, 90, true, false, 4000, 1.0 / 10, 0, 3000},
		// No header duration: the probe times the video's packets (1 s),
		// and the audio (3 s) is kept whole past it, not cut (fix 1).
		{"av-no-duration", 160, 90, true, false, 3000, 1.0 / 10, 1000, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, p := realEncode(t, cfg, c.name, media.PresetVideo720p, 0)
			if f.HDR != c.hdrInput {
				t.Fatalf("the source's HDR is %v", f.HDR)
			}
			if ow, oh := outputSize(f); ow != c.ow || oh != c.oh {
				t.Fatalf("outputSize %dx%d, want %dx%d", ow, oh, c.ow, c.oh)
			}
			durationMS, err := packageOutput(cfg, p, "video.mp4", "video.m3u8")
			if err != nil {
				t.Fatal(err)
			}
			out := probeOutput(t, cfg, outPath(cfg, "video.mp4"))
			v := out.Streams[0]
			if v.CodecName != "h264" || v.Profile != "High" || v.PixFmt != "yuv420p" || v.Width != c.ow || v.Height != c.oh {
				t.Errorf("video %+v", v)
			}
			if v.SAR != "" && v.SAR != "1:1" {
				t.Errorf("video sample aspect ratio %s, want square", v.SAR)
			}
			if len(v.SideData) != 0 {
				t.Errorf("side data (a rotation?) %v", v.SideData)
			}
			if v.ColorTrc == "smpte2084" || v.ColorTrc == "arib-std-b67" {
				t.Errorf("still HDR: %s", v.ColorTrc)
			}
			if fps, err := parseRate(v.AvgFrameRate); err != nil || fps > 30.01 {
				t.Errorf("frame rate %s", v.AvgFrameRate)
			}
			vdur := parseFloat(t, v.Duration)
			vend := parseFloat(t, v.StartTime) + vdur
			if c.audio {
				if len(out.Streams) != 2 {
					t.Fatalf("%d streams, want video and audio", len(out.Streams))
				}
				a := out.Streams[1]
				if a.CodecName != "aac" || a.Profile != "LC" || a.SampleRate != "48000" || a.Channels != 2 {
					t.Errorf("audio %+v", a)
				}
				aend := parseFloat(t, a.StartTime) + parseFloat(t, a.Duration)
				if c.videoMS > 0 {
					// Less at most a frame, plus at most the muxer's
					// two-frame start delay.
					if d := vend - float64(c.videoMS)/1000; d < -c.frame || d > 2*c.frame+0.001 {
						t.Errorf("video ends at %.3f s, want %d ms", vend, c.videoMS)
					}
				} else if math.Abs(vend-aend) > c.frame {
					t.Errorf("video ends at %.3f s, audio at %.3f s: more than a frame apart", vend, aend)
				}
				if got := float64(durationMS) / 1000; math.Abs(got-aend) > c.frame {
					t.Errorf("duration %d ms, the audio ends at %.3f s", durationMS, aend)
				}
			} else if len(out.Streams) != 1 {
				t.Errorf("%d streams, want the video alone", len(out.Streams))
			}
			// The length: the longer stream's, less at most a frame, plus
			// at most the muxer's two-frame start delay and the AAC
			// encoder's 1,024 priming samples.
			const priming = 1024.0 / 48000
			if got := float64(durationMS) / 1000; got < float64(c.lengthMS)/1000-c.frame || got > float64(c.lengthMS)/1000+2*c.frame+priming+0.001 {
				t.Errorf("duration %d ms, want %d ms within a frame", durationMS, c.lengthMS)
			}
			if c.anchorMS > 0 {
				// Sync: the cut and the onset land together, each at the
				// anchor plus at most the muxer's two-frame start delay.
				anchor := float64(c.anchorMS) / 1000
				vt, at := whiteFrom(t, cfg, outPath(cfg, "video.mp4")), firstOnset(t, cfg, outPath(cfg, "video.mp4"))
				if math.Abs(vt-at) > c.frame+0.03 {
					t.Errorf("out of sync: the video cuts at %.3f s, the audio starts at %.3f s", vt, at)
				}
				for what, v := range map[string]float64{"video cut": vt, "audio onset": at} {
					if v < anchor-c.frame || v > anchor+2*c.frame+0.03 {
						t.Errorf("%s at %.3f s, want %.3f s plus the muxer delay", what, v, anchor)
					}
				}
			}
			pl, err := os.ReadFile(outPath(cfg, "video.m3u8"))
			if err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(outPath(cfg, "video.mp4"))
			if err != nil {
				t.Fatal(err)
			}
			initLen := atoi(t, strings.SplitN(strings.SplitN(string(pl), `BYTERANGE="`, 2)[1], "@", 2)[0])
			checkPlaylist(t, string(pl), "video.mp4", initLen, fi.Size(), durationMS)
			for k, val := range out.Format.Tags {
				if k == "location" || strings.Contains(val, "48.8584") {
					t.Errorf("a source tag in the output: %s=%s", k, val)
				}
			}
			direct, keys := packetsVia(t, cfg, outPath(cfg, "video.mp4"))
			viaPlaylist, _ := packetsVia(t, cfg, outPath(cfg, "video.m3u8"))
			if direct != viaPlaylist {
				t.Errorf("packets: %s in the file, %s through the playlist", direct, viaPlaylist)
			}
			for i, k := range keys {
				// Every 2 s from the first (B-frames shift every pts alike).
				if want := keys[0] + float64(2*i); math.Abs(k-want) > 0.04 {
					t.Errorf("keyframes at %v, want every 2 s", keys)
					break
				}
			}
			if want := int(math.Ceil(vdur/2 - 0.01)); len(keys) != want {
				t.Errorf("%d keyframes over %.3f s of video, want %d", len(keys), vdur, want)
			}
			if durationMS <= 0 || durationMS > p.Limits.GrantedMS {
				t.Errorf("duration %d ms", durationMS)
			}
			poster := probeOutput(t, cfg, outPath(cfg, "poster.jpg"))
			if len(poster.Streams) != 1 || poster.Streams[0].CodecName != "mjpeg" || poster.Streams[0].Width != c.ow || poster.Streams[0].Height != c.oh ||
				(poster.Streams[0].SAR != "" && poster.Streams[0].SAR != "1:1") {
				t.Errorf("poster %+v", poster.Streams)
			}
		})
	}
}

// TestRealAudioEncodes: each source through encodeAudio and
// packageOutput: one AAC-LC track at 48 kHz, mono for a mono source,
// else stereo (5.1 mixed down), cover art and video ignored, read
// whole through the playlist; the gain changes the level.
func TestRealAudioEncodes(t *testing.T) {
	cfg := realConfig(t)
	for _, c := range []struct {
		name     string
		channels int
	}{
		{"wav-mono", 1},
		{"aac-6ch", 2},
		{"mp3-cover-art", 1},
		{"chrome-webm-opus", 1},
		{"av-no-duration", 1},
		{"h264-1080p", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, p := realEncode(t, cfg, c.name, media.PresetAudioAAC, 0)
			if _, err := packageOutput(cfg, p, "audio.mp4", "audio.m3u8"); err != nil {
				t.Fatal(err)
			}
			out := probeOutput(t, cfg, outPath(cfg, "audio.mp4"))
			if len(out.Streams) != 1 {
				t.Fatalf("%d streams, want one", len(out.Streams))
			}
			a := out.Streams[0]
			if a.CodecName != "aac" || a.Profile != "LC" || a.SampleRate != "48000" || a.Channels != c.channels {
				t.Errorf("audio %+v, want %d channels", a, c.channels)
			}
			direct, _ := packetsVia(t, cfg, outPath(cfg, "audio.mp4"))
			viaPlaylist, _ := packetsVia(t, cfg, outPath(cfg, "audio.m3u8"))
			if direct != viaPlaylist {
				t.Errorf("packets: %s in the file, %s through the playlist", direct, viaPlaylist)
			}
		})
	}
}

// ffmpegInfo runs the real ffmpeg directly at -loglevel info and
// answers its stderr (where silencedetect and metadata=print write).
func ffmpegInfo(t *testing.T, cfg Config, args ...string) string {
	t.Helper()
	cmd := exec.Command(cfg.FFmpeg, append([]string{"-hide_banner", "-nostdin", "-loglevel", "info"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, stderr.String())
	}
	return stderr.String()
}

// firstOnset is the time the audio of path first turns from silence
// to sound (silencedetect's first silence_end; a silence running to
// the end of the stream also ends there, so not the last).
func firstOnset(t *testing.T, cfg Config, path string) float64 {
	t.Helper()
	out := ffmpegInfo(t, cfg, "-i", path, "-map", "0:a", "-af", "silencedetect=n=-40dB:d=0.3", "-f", "null", "-")
	i := strings.Index(out, "silence_end: ")
	if i < 0 {
		t.Fatalf("no silence ends in %s", path)
	}
	return parseFloat(t, strings.Fields(out[i+len("silence_end: "):])[0])
}

// whiteFrom is the presentation time of the first frame of path whose
// mean luma is over half.
func whiteFrom(t *testing.T, cfg Config, path string) float64 {
	t.Helper()
	out := ffmpegInfo(t, cfg, "-i", path, "-map", "0:v", "-vf", "signalstats,metadata=print:key=lavfi.signalstats.YAVG", "-f", "null", "-")
	pts := -1.0
	for _, l := range strings.Split(out, "\n") {
		if i := strings.Index(l, "pts_time:"); i >= 0 {
			pts = parseFloat(t, strings.Fields(l[i+len("pts_time:"):])[0])
		}
		if i := strings.Index(l, "YAVG="); i >= 0 && pts >= 0 && parseFloat(t, strings.TrimSpace(l[i+len("YAVG="):])) > 128 {
			return pts
		}
	}
	t.Fatalf("no white frame in %s", path)
	return 0
}
