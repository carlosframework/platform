package mediahandler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// fixture reads testdata/probe/<name>.json.
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := probeFixtures.ReadFile("testdata/probe/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestParseProbeFixtures: the facts each fixture yields under its
// preset (a sample aspect ratio only where ffprobe 7.1.5 printed one:
// the generated video fixtures, plan 3 Task 4 fix 1). Most are the real ffprobe's answers (TestRealProbeMatchesFixtures
// keeps them so); the Chrome WebM and av-no-duration have no duration in
// their header, so parseProbe answers 0 and probe runs the packet pass.
func TestParseProbeFixtures(t *testing.T) {
	v, a := media.PresetVideo720p, media.PresetAudioAAC
	cases := map[string]struct {
		preset string
		want   probeFacts
	}{
		"iphone-hevc-hlg-portrait": {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 1920, Height: 1080, Rotation: -90, SARNum: 1, SARDen: 1, FPS: 30, HDR: true, VideoCodec: "hevc", AudioCodec: "aac", Channels: 2, DurationMS: 1000}},
		"dolby-vision-8-4":         {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 3840, Height: 2160, Rotation: -90, FPS: 60, HDR: true, DolbyVisionProfile: 8, VideoCodec: "hevc", AudioCodec: "aac", Channels: 2, DurationMS: 8000}},
		"vfr-screen-recording":     {v, probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 640, Height: 400, SARNum: 1, SARDen: 1, FPS: 1800.0 / 59, VideoCodec: "h264", DurationMS: 1967}},
		"chrome-webm-opus":         {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "opus", Channels: 1}},
		"av-no-duration":           {a, probeFacts{VideoIndex: -1, AudioIndex: 1, AudioCodec: "opus", Channels: 1}},
		"dolby-vision-5":           {v, probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 1920, Height: 1080, FPS: 24000.0 / 1001, HDR: true, DolbyVisionProfile: 5, VideoCodec: "hevc", DurationMS: 20020}},
		"mp3-cover-art":            {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "mp3", Channels: 1, DurationMS: 3031}},
		"m4a-cover-art":            {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: 1, DurationMS: 3000}},
		"mka-cover-art":            {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "flac", Channels: 1, DurationMS: 2000}},
		"h264-subtitle":            {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 160, Height: 90, SARNum: 1, SARDen: 1, FPS: 10, VideoCodec: "h264", AudioCodec: "aac", Channels: 1, DurationMS: 2000}},
		"h264-4k60":                {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 3840, Height: 2160, SARNum: 1, SARDen: 1, FPS: 60, VideoCodec: "h264", AudioCodec: "aac", Channels: 2, DurationMS: 50}},
		"h264-120fps":              {v, probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 320, Height: 180, SARNum: 1, SARDen: 1, FPS: 120, VideoCodec: "h264", DurationMS: 1000}},
		"bomb-30000":               {v, probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 30000, Height: 30000, FPS: 1, VideoCodec: "h264", DurationMS: 1000}},
		"lying-10h":                {v, probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 1280, Height: 720, FPS: 30, VideoCodec: "h264", DurationMS: 36000000}},
		"wav-mono":                 {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "pcm_s16le", Channels: 1, DurationMS: 2500}},
		"aac-6ch":                  {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: 6, DurationMS: 2000}},
		// Hand-written for Run's ok-video and ok-audio (plan 3 Task 6).
		"ok-av":    {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 160, Height: 90, SARNum: 1, SARDen: 1, FPS: 30, VideoCodec: "h264", AudioCodec: "aac", Channels: 2, DurationMS: 9000}},
		"ok-audio": {a, probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: 2, DurationMS: 9000}},
		// The real ffprobe's answer for the corpus's alias-dref MP4
		// (plan 3 Task 7): both tracks listed, though their data is
		// skipped with -enable_drefs 0.
		"dref-alis": {v, probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 160, Height: 90, SARNum: 1, SARDen: 1, FPS: 10, VideoCodec: "h264", AudioCodec: "aac", Channels: 1, DurationMS: 2000}},
	}
	entries, err := probeFixtures.ReadDir("testdata/probe")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		seen++
		c, ok := cases[name]
		if !ok {
			t.Errorf("fixture %s has no expected facts", name)
			continue
		}
		got, err := parseProbe(fixture(t, name), c.preset)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, c.want)
		}
	}
	if seen != len(cases) {
		t.Errorf("%d fixtures, %d expected", seen, len(cases))
	}
}

// TestParseProbeRules: rotation from the display matrix, else the
// rotate tag (whose sign is the other way about); FPS from the average
// unless it is 0/0; HDR from the transfer or Dolby Vision side data;
// duration from the format, else the longest taken stream.
func TestParseProbeRules(t *testing.T) {
	type c struct {
		name string
		json string
		want func(probeFacts) bool
	}
	v := func(extra string) string {
		return `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360,"avg_frame_rate":"25/1","r_frame_rate":"25/1"` + extra + `}],"format":{"duration":"1.5"}}`
	}
	cases := []c{
		{"rotate tag 90 is matrix -90", v(`,"tags":{"rotate":"90"}`), func(f probeFacts) bool { return f.Rotation == -90 }},
		{"rotate tag 270 is matrix 90", v(`,"tags":{"rotate":"270"}`), func(f probeFacts) bool { return f.Rotation == 90 }},
		{"rotate tag 180", v(`,"tags":{"rotate":"180"}`), func(f probeFacts) bool { return f.Rotation == 180 }},
		{"matrix wins over the tag", v(`,"tags":{"rotate":"90"},"side_data_list":[{"side_data_type":"Display Matrix","rotation":180}]`), func(f probeFacts) bool { return f.Rotation == 180 }},
		{"matrix -180 is 180", v(`,"side_data_list":[{"side_data_type":"Display Matrix","rotation":-180}]`), func(f probeFacts) bool { return f.Rotation == 180 }},
		{"matrix 270 is -90", v(`,"side_data_list":[{"side_data_type":"Display Matrix","rotation":270}]`), func(f probeFacts) bool { return f.Rotation == -90 }},
		{"matrix 89.6 rounds to 90", v(`,"side_data_list":[{"side_data_type":"Display Matrix","rotation":89.6}]`), func(f probeFacts) bool { return f.Rotation == 90 }},
		{"matrix 1e300 is a multiple of 90", v(`,"side_data_list":[{"side_data_type":"Display Matrix","rotation":1e300}]`), func(f probeFacts) bool { return f.Rotation%90 == 0 && f.Rotation > -180 && f.Rotation <= 180 }},
		{"no rotation", v(``), func(f probeFacts) bool { return f.Rotation == 0 }},
		{"pq is hdr", v(`,"color_transfer":"smpte2084"`), func(f probeFacts) bool { return f.HDR }},
		{"hlg is hdr", v(`,"color_transfer":"arib-std-b67"`), func(f probeFacts) bool { return f.HDR }},
		{"bt709 is not hdr", v(`,"color_transfer":"bt709"`), func(f probeFacts) bool { return !f.HDR }},
		{"dolby vision side data is hdr", v(`,"side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":7}]`), func(f probeFacts) bool { return f.HDR && f.DolbyVisionProfile == 7 }},
		{"duration from the format", v(``), func(f probeFacts) bool { return f.DurationMS == 1500 }},
		{"sub-millisecond rounds up", `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac","channels":2}],"format":{"duration":"1.0001"}}`, func(f probeFacts) bool { return f.DurationMS == 1001 }},
		{"no format duration: the longest taken stream", `{"streams":[{"index":0,"codec_type":"video","codec_name":"vp9","width":2,"height":2,"duration":"3.000000"},{"index":1,"codec_type":"audio","codec_name":"opus","duration":"4.250000"},{"index":2,"codec_type":"audio","codec_name":"opus","duration":"99.0"}],"format":{}}`, func(f probeFacts) bool { return f.DurationMS == 4250 }},
		{"format duration N/A", `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac","duration":"2.0"}],"format":{"duration":"N/A"}}`, func(f probeFacts) bool { return f.DurationMS == 2000 }},
		{"a huge duration saturates", `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"99999999999999999999999.5"}}`, func(f probeFacts) bool { return f.DurationMS == maxDurationMS }},
		{"no streams", `{"streams":[],"format":{"duration":"1"}}`, func(f probeFacts) bool { return f.VideoIndex == -1 && f.AudioIndex == -1 }},
		{"no stream list", `{"format":{"duration":"1"}}`, func(f probeFacts) bool { return f.VideoIndex == -1 && f.AudioIndex == -1 }},
		{"second video ignored", `{"streams":[{"index":0,"codec_type":"video","codec_name":"av1","width":10,"height":20},{"index":1,"codec_type":"video","codec_name":"mpeg2video","width":30000,"height":30000}],"format":{"duration":"1"}}`, func(f probeFacts) bool { return f.VideoCodec == "av1" && f.Width == 10 }},
	}
	for _, c := range cases {
		f, err := parseProbe([]byte(c.json), media.PresetVideo720p)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !c.want(f) {
			t.Errorf("%s: %+v", c.name, f)
		}
	}
	// What parseProbe refuses: it is ffprobe's output, but ffprobe has
	// read hostile input.
	for name, j := range map[string]string{
		"not json":            `ffprobe: error`,
		"trailing data":       `{"streams":[]} {}`,
		"negative width":      `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":-1,"height":2}]}`,
		"negative channels":   `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac","channels":-2}]}`,
		"negative index":      `{"streams":[{"index":-1,"codec_type":"audio","codec_name":"aac"}]}`,
		"negative duration":   `{"streams":[],"format":{"duration":"-5.0"}}`,
		"nan duration":        `{"streams":[],"format":{"duration":"NaN"}}`,
		"inf duration":        `{"streams":[],"format":{"duration":"Inf"}}`,
		"exponent duration":   `{"streams":[],"format":{"duration":"1e9"}}`,
		"numeric duration":    `{"streams":[],"format":{"duration":12}}`,
		"bad stream dur":      `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac","duration":"x"}],"format":{}}`,
		"negative frame rate": `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"avg_frame_rate":"-30/1"}]}`,
		"zero denominator":    `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"avg_frame_rate":"30/0"}]}`,
		"rational garbage":    `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"avg_frame_rate":"thirty"}]}`,
		"bad rotate tag":      `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"tags":{"rotate":"up"}}]}`,
		"a top-level array":   `[]`,
	} {
		if f, err := parseProbe([]byte(j), media.PresetVideo720p); err == nil {
			t.Errorf("%s: parseProbe accepted it: %+v", name, f)
		}
	}
}

// TestFrameRateUsesTheAverage (Review Focus 2): a VFR screen recording
// whose r_frame_rate is 120/1 averages 29.97 and converts; a true
// 120 fps source is refused; r_frame_rate counts only when the average
// is 0/0.
func TestFrameRateUsesTheAverage(t *testing.T) {
	l := media.JobLimits{GrantedMS: 600000, GrantedBy: grantedByClass, MaxMS: 7200000, MaxHiMS: 1800000}
	vfr, err := parseProbe(fixture(t, "vfr-screen-recording"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if err := check(vfr, media.PresetVideo720p, l); err != nil {
		t.Errorf("VFR recording (avg 29.97, r 120): %v, want it to convert", err)
	}
	fast, err := parseProbe(fixture(t, "h264-120fps"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if code := codeOf(check(fast, media.PresetVideo720p, l)); code != media.CodeSourceFrameRate {
		t.Errorf("true 120 fps: %s, want source_frame_rate", code)
	}
	for _, c := range []struct {
		avg, r string
		want   float64
	}{
		{"0/0", "120/1", 120},
		{"0/0", "0/0", 0},
		{"", "24/1", 24},
		{"30000/1001", "120/1", 30000.0 / 1001},
		{"60/1", "90000/1", 60},
	} {
		j := `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"avg_frame_rate":"` + c.avg + `","r_frame_rate":"` + c.r + `"}]}`
		f, err := parseProbe([]byte(j), media.PresetVideo720p)
		if err != nil || f.FPS != c.want {
			t.Errorf("avg %q r %q: FPS %v, %v; want %v", c.avg, c.r, f.FPS, err, c.want)
		}
	}
}

// TestAttachedPictureIsNotVideo (Review Focus 4, preflight F17): an M4A
// or MKA with cover art is no_video under video-720p, not
// unsupported_video_codec; under audio-aac it and the MP3 convert. (An
// MP3 under video-720p never gets here: TestSniffTable.)
func TestAttachedPictureIsNotVideo(t *testing.T) {
	l := media.JobLimits{GrantedMS: 7200000, GrantedBy: grantedByClass, MaxMS: 28800000}
	for _, name := range []string{"m4a-cover-art", "mka-cover-art"} {
		f, err := parseProbe(fixture(t, name), media.PresetVideo720p)
		if err != nil {
			t.Fatal(err)
		}
		if code := codeOf(check(f, media.PresetVideo720p, l)); code != media.CodeNoVideo {
			t.Errorf("%s under video-720p: %s, want no_video", name, code)
		}
	}
	for _, name := range []string{"m4a-cover-art", "mka-cover-art", "mp3-cover-art"} {
		f, err := parseProbe(fixture(t, name), media.PresetAudioAAC)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(f, media.PresetAudioAAC, l); err != nil {
			t.Errorf("%s under audio-aac: %v, want it to convert", name, err)
		}
	}
}

// limitsFor are generous limits for preset: the checks under test are
// the only ones that can fail.
func limitsFor(preset string) media.JobLimits {
	if preset == media.PresetAudioAAC {
		return media.JobLimits{GrantedMS: 28800000, GrantedBy: grantedByClass, MaxMS: 28800000}
	}
	return media.JobLimits{GrantedMS: 7200000, GrantedBy: grantedByClass, MaxMS: 7200000, MaxHiMS: 1800000}
}

// goodVideo passes every video-720p check.
func goodVideo() probeFacts {
	return probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 1920, Height: 1080, FPS: 30, VideoCodec: "h264", AudioCodec: "aac", Channels: 2, DurationMS: 60000}
}

// TestCheckTable: each check alone, at its boundary.
func TestCheckTable(t *testing.T) {
	video, audio := media.PresetVideo720p, media.PresetAudioAAC
	type c struct {
		name   string
		preset string
		edit   func(*probeFacts, *media.JobLimits)
		want   string
	}
	cases := []c{
		{"good video", video, func(*probeFacts, *media.JobLimits) {}, ""},
		{"video without audio", video, func(f *probeFacts, _ *media.JobLimits) { f.AudioIndex, f.AudioCodec = -1, "" }, ""},
		{"no video", video, func(f *probeFacts, _ *media.JobLimits) { f.VideoIndex = -1 }, media.CodeNoVideo},
		{"no audio", audio, func(f *probeFacts, _ *media.JobLimits) { f.AudioIndex = -1 }, media.CodeNoAudio},
		{"audio ignores the video", audio, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec, f.Width, f.FPS = "mpeg4", 30000, 500 }, ""},
		{"mpeg4 video", video, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec = "mpeg4" }, media.CodeUnsupportedVideoCodec},
		{"prores video", video, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec = "prores" }, media.CodeUnsupportedVideoCodec},
		{"ac3 audio under video", video, func(f *probeFacts, _ *media.JobLimits) { f.AudioCodec = "ac3" }, media.CodeUnsupportedAudioCodec},
		{"alac audio", audio, func(f *probeFacts, _ *media.JobLimits) { f.AudioCodec = "alac" }, media.CodeUnsupportedAudioCodec},
		{"4096 wide", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = media.MaxSide, 2000 }, ""},
		{"4097 wide", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = media.MaxSide+1, 100 }, media.CodeSourceDimensions},
		{"4097 tall", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 100, media.MaxSide+1 }, media.CodeSourceDimensions},
		{"3840x2160 exactly", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 3840, 2160 }, ""},
		{"2160x3840 exactly", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 2160, 3840 }, ""},
		{"4096x2026: one pixel row over", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 4096, 2026 }, media.CodeSourceDimensions},
		{"4096x2025 fits", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 4096, 2025 }, ""},
		{"zero width", video, func(f *probeFacts, _ *media.JobLimits) { f.Width = 0 }, media.CodeUnreadable},
		{"negative height", video, func(f *probeFacts, _ *media.JobLimits) { f.Height = -1080 }, media.CodeUnreadable},
		{"60 fps", video, func(f *probeFacts, _ *media.JobLimits) { f.FPS = media.MaxFPS }, ""},
		{"60.01 fps", video, func(f *probeFacts, _ *media.JobLimits) { f.FPS = 60.01 }, media.CodeSourceFrameRate},
		{"negative fps", video, func(f *probeFacts, _ *media.JobLimits) { f.FPS = -1 }, media.CodeUnreadable},
		{"no duration", video, func(f *probeFacts, _ *media.JobLimits) { f.DurationMS = 0 }, media.CodeUnreadable},
		{"negative duration", audio, func(f *probeFacts, _ *media.JobLimits) { f.DurationMS = -1 }, media.CodeUnreadable},
		{"at the maximum", video, func(f *probeFacts, l *media.JobLimits) { f.DurationMS = l.MaxMS }, ""},
		{"over the maximum", video, func(f *probeFacts, l *media.JobLimits) { f.DurationMS = l.MaxMS + 1 }, media.CodeSourceTooLong},
		{"1080p portrait uses the maximum", video, func(f *probeFacts, l *media.JobLimits) {
			f.Width, f.Height, f.DurationMS = 1080, 1920, l.MaxHiMS+1
		}, ""},
		{"above 1080p uses the hi maximum", video, func(f *probeFacts, l *media.JobLimits) {
			f.Width, f.Height, f.DurationMS = 2560, 1440, l.MaxHiMS+1
		}, media.CodeSourceTooLong},
		{"above 1080p at the hi maximum", video, func(f *probeFacts, l *media.JobLimits) {
			f.Width, f.Height, f.DurationMS = 1440, 2560, l.MaxHiMS
		}, ""},
		{"1920x1081 is above 1080p", video, func(f *probeFacts, l *media.JobLimits) {
			f.Width, f.Height, f.DurationMS = 1920, 1081, l.MaxHiMS+1
		}, media.CodeSourceTooLong},
		{"audio has no hi maximum", audio, func(f *probeFacts, l *media.JobLimits) {
			f.Width, f.Height, f.DurationMS = 3840, 2160, l.MaxMS
		}, ""},
		// The short video class takes nothing above 1080p (spec §11 A7).
		{"short class: above 1080p needs the long class", video, func(f *probeFacts, l *media.JobLimits) {
			l.Above1080pNeedsLong = true
			f.Width, f.Height = 3840, 2160
		}, media.CodeNeedsLongClass},
		{"short class: 1920x1081 needs the long class", video, func(f *probeFacts, l *media.JobLimits) {
			l.Above1080pNeedsLong = true
			f.Width, f.Height = 1920, 1081
		}, media.CodeNeedsLongClass},
		{"short class: 1080p converts", video, func(_ *probeFacts, l *media.JobLimits) { l.Above1080pNeedsLong = true }, ""},
		{"short class: 1080p portrait converts", video, func(f *probeFacts, l *media.JobLimits) {
			l.Above1080pNeedsLong = true
			f.Width, f.Height = 1080, 1920
		}, ""},
		{"short class: over the hi maximum is too long first", video, func(f *probeFacts, l *media.JobLimits) {
			l.Above1080pNeedsLong = true
			f.Width, f.Height, f.DurationMS = 3840, 2160, l.MaxHiMS+1
		}, media.CodeSourceTooLong},
		{"long class: above 1080p converts", video, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 3840, 2160 }, ""},
		{"audio ignores the short-class rule", audio, func(f *probeFacts, l *media.JobLimits) {
			l.Above1080pNeedsLong = true
			f.Width, f.Height = 3840, 2160
		}, ""},
		// HDR up to 1080p has its own maximum (spec §11 A7).
		{"hdr 1080p over the hdr maximum", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 4500000
			f.HDR, f.DurationMS = true, 4500001
		}, media.CodeSourceTooLong},
		{"hdr 1080p at the hdr maximum", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 4500000
			f.HDR, f.DurationMS = true, 4500000
		}, ""},
		{"sdr 1080p past the hdr maximum", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 4500000
			f.DurationMS = 4500001
		}, ""},
		{"hdr above 1080p uses the hi maximum", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 4500000
			f.HDR, f.Width, f.Height, f.DurationMS = true, 3840, 2160, l.MaxHiMS+1
		}, media.CodeSourceTooLong},
		{"hdr above 1080p at the hi maximum", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 4500000
			f.HDR, f.Width, f.Height, f.DurationMS = true, 3840, 2160, l.MaxHiMS
		}, ""},
		{"no hdr maximum in the payload is the maximum", video, func(f *probeFacts, l *media.JobLimits) {
			f.HDR, f.DurationMS = true, l.MaxMS
		}, ""},
		{"hdr maximum over the maximum is held to it", video, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = l.MaxMS + 60000
			f.HDR, f.DurationMS = true, l.MaxMS+1
		}, media.CodeSourceTooLong},
		{"audio has no hdr maximum", audio, func(f *probeFacts, l *media.JobLimits) {
			l.MaxHDRMS = 60000
			f.HDR, f.DurationMS = true, 60001
		}, ""},
		{"over the class grant", video, func(f *probeFacts, l *media.JobLimits) { l.GrantedMS = 600000; f.DurationMS = 600001 }, media.CodeNeedsLongClass},
		{"at the class grant", video, func(f *probeFacts, l *media.JobLimits) { l.GrantedMS = 600000; f.DurationMS = 600000 }, ""},
		{"over the allowance", audio, func(f *probeFacts, l *media.JobLimits) {
			l.GrantedMS, l.GrantedBy = 60000, "allowance"
			f.DurationMS = 60001
		}, media.CodeAllowanceExceeded},
		{"an unknown granter is the allowance", audio, func(f *probeFacts, l *media.JobLimits) {
			l.GrantedMS, l.GrantedBy = 60000, ""
			f.DurationMS = 60001
		}, media.CodeAllowanceExceeded},
		{"dolby vision 5 converts by default", video, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec, f.HDR, f.DolbyVisionProfile = "hevc", true, 5 }, ""},
		{"unknown preset", "video-4k", func(*probeFacts, *media.JobLimits) {}, media.CodeEngineFailed},
	}
	for _, pc := range []string{"pcm_u8", "pcm_s16le", "pcm_s16be", "pcm_s24le", "pcm_s24be", "pcm_s32le", "pcm_s32be", "pcm_f32le", "pcm_f32be", "pcm_f64le", "pcm_f64be", "pcm_alaw", "pcm_mulaw", "aac", "opus", "vorbis", "mp3", "flac"} {
		cases = append(cases, c{"audio " + pc, audio, func(f *probeFacts, _ *media.JobLimits) { f.AudioCodec = pc }, ""})
	}
	// Preflight F18: only the decoder allow-list's PCM names.
	for _, pc := range []string{"pcm_s16le_planar", "pcm_bluray", "pcm_s8", "pcm_dvd", "pcm_s24daud", "pcm_", "pcm_f16le", "mp3float", "libopus"} {
		cases = append(cases, c{"audio " + pc, audio, func(f *probeFacts, _ *media.JobLimits) { f.AudioCodec = pc }, media.CodeUnsupportedAudioCodec})
	}
	for _, vc := range []string{"h264", "hevc", "vp8", "vp9", "av1"} {
		cases = append(cases, c{"video " + vc, video, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec = vc }, ""})
	}
	for _, vc := range []string{"libdav1d", "mjpeg", "png", "H264", ""} {
		cases = append(cases, c{"video " + vc, video, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec = vc }, media.CodeUnsupportedVideoCodec})
	}
	for _, c := range cases {
		f, l := goodVideo(), limitsFor(c.preset)
		if c.preset == audio {
			f = probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: 2, DurationMS: 60000}
		}
		c.edit(&f, &l)
		got := ""
		if err := check(f, c.preset, l); err != nil {
			got = codeOf(err)
		}
		if got != c.want {
			t.Errorf("%s: check = %q, want %q (%+v)", c.name, got, c.want, f)
		}
	}
}

// TestDolbyVision5RefusedWhenTheSpikeSaysSo: with refuseDolbyVision5
// set, profile 5 is unsupported_hdr, and nothing else is.
func TestDolbyVision5RefusedWhenTheSpikeSaysSo(t *testing.T) {
	old := refuseDolbyVision5
	refuseDolbyVision5 = true
	t.Cleanup(func() { refuseDolbyVision5 = old })
	dv5, err := parseProbe(fixture(t, "dolby-vision-5"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if code := codeOf(check(dv5, media.PresetVideo720p, limitsFor(media.PresetVideo720p))); code != media.CodeUnsupportedHDR {
		t.Errorf("dolby vision 5: %s, want unsupported_hdr", code)
	}
	dv8, err := parseProbe(fixture(t, "dolby-vision-8-4"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if err := check(dv8, media.PresetVideo720p, limitsFor(media.PresetVideo720p)); err != nil {
		t.Errorf("dolby vision 8.4: %v, want it to convert", err)
	}
}

// TestCheckOrder: a source failing several checks reports the first in
// spec §6's order. Each row fails its own check and every later one.
func TestCheckOrder(t *testing.T) {
	worst := func() (probeFacts, media.JobLimits) {
		// Every check fails: no audio stream, wrong codecs, too big,
		// too fast, too long for everything, Dolby Vision 5.
		return probeFacts{VideoIndex: -1, AudioIndex: 2, Width: 30000, Height: 30000, FPS: 240, VideoCodec: "mpeg4", AudioCodec: "ac3", DurationMS: 99999999, DolbyVisionProfile: 5, HDR: true},
			media.JobLimits{GrantedMS: 600000, GrantedBy: grantedByClass, MaxMS: 7200000, MaxHiMS: 1800000, Above1080pNeedsLong: true}
	}
	old := refuseDolbyVision5
	refuseDolbyVision5 = true
	t.Cleanup(func() { refuseDolbyVision5 = old })
	steps := []struct {
		want string
		fix  func(*probeFacts, *media.JobLimits)
	}{
		{media.CodeNoVideo, func(f *probeFacts, _ *media.JobLimits) { f.VideoIndex = 0 }},
		{media.CodeUnsupportedVideoCodec, func(f *probeFacts, _ *media.JobLimits) { f.VideoCodec = "hevc" }},
		{media.CodeUnsupportedAudioCodec, func(f *probeFacts, _ *media.JobLimits) { f.AudioCodec = "aac" }},
		{media.CodeSourceDimensions, func(f *probeFacts, _ *media.JobLimits) { f.Width, f.Height = 3840, 2160 }},
		{media.CodeSourceFrameRate, func(f *probeFacts, _ *media.JobLimits) { f.FPS = 30 }},
		{media.CodeSourceTooLong, func(f *probeFacts, _ *media.JobLimits) { f.DurationMS = 1800000 }},
		{media.CodeNeedsLongClass, func(_ *probeFacts, l *media.JobLimits) { l.Above1080pNeedsLong = false }},
		{media.CodeNeedsLongClass, func(f *probeFacts, _ *media.JobLimits) { f.DurationMS = 600000 }},
		{media.CodeUnsupportedHDR, func(f *probeFacts, _ *media.JobLimits) { f.DolbyVisionProfile = 8 }},
		{"", nil},
	}
	f, l := worst()
	for _, s := range steps {
		got := ""
		if err := check(f, media.PresetVideo720p, l); err != nil {
			got = codeOf(err)
		}
		if got != s.want {
			t.Fatalf("check = %q, want %q (%+v)", got, s.want, f)
		}
		if s.fix != nil {
			s.fix(&f, &l)
		}
	}
}

// TestLyingDurationIsTooLong: a header claiming 10 hours over a
// 4-second stream is believed (the header is what the job is held to),
// and is source_too_long, not converted.
func TestLyingDurationIsTooLong(t *testing.T) {
	f, err := parseProbe(fixture(t, "lying-10h"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if code := codeOf(check(f, media.PresetVideo720p, limitsFor(media.PresetVideo720p))); code != media.CodeSourceTooLong {
		t.Errorf("lying 10 h: %s, want source_too_long", code)
	}
}

// TestBombIsDimensions: a 30000x30000 header is source_dimensions
// before anything decodes it; so are a side over MaxSide and a frame
// over MaxDimensions' pixels.
func TestBombIsDimensions(t *testing.T) {
	f, err := parseProbe(fixture(t, "bomb-30000"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if code := codeOf(check(f, media.PresetVideo720p, limitsFor(media.PresetVideo720p))); code != media.CodeSourceDimensions {
		t.Errorf("30000x30000: %s, want source_dimensions", code)
	}
	if fmt.Sprintf("%dx%d", 3840, 2160) != media.MaxDimensions || media.MaxPixels != 3840*2160 {
		t.Errorf("media.MaxPixels %d is not media.MaxDimensions %s", media.MaxPixels, media.MaxDimensions)
	}
	// The 4K60 fixture is at every video limit, and converts.
	ok, err := parseProbe(fixture(t, "h264-4k60"), media.PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if err := check(ok, media.PresetVideo720p, limitsFor(media.PresetVideo720p)); err != nil {
		t.Errorf("4K60: %v", err)
	}
}

// FuzzParseProbe: arbitrary bytes never panic, and never yield facts
// that pass check with a negative or zero size, frame rate or duration,
// or a negative stream index.
func FuzzParseProbe(f *testing.F) {
	entries, err := probeFixtures.ReadDir("testdata/probe")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if b, err := probeFixtures.ReadFile("testdata/probe/" + e.Name()); err == nil {
			f.Add(b)
		}
	}
	f.Add([]byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":-1,"height":-1}],"format":{"duration":"-1"}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
			facts, err := parseProbe(b, preset)
			if err != nil {
				continue
			}
			if facts.Channels < 0 || facts.DurationMS < 0 || facts.FPS < 0 || facts.Width < 0 || facts.Height < 0 {
				t.Fatalf("%s: parseProbe yielded %+v", preset, facts)
			}
			if preset == media.PresetAudioAAC && facts.VideoIndex != -1 {
				t.Fatalf("audio-aac took a video stream: %+v", facts)
			}
			if check(facts, preset, limitsFor(preset)) != nil {
				continue
			}
			if facts.DurationMS <= 0 {
				t.Fatalf("%s: check passed %+v", preset, facts)
			}
			if preset == media.PresetVideo720p && (facts.VideoIndex < 0 || facts.Width <= 0 || facts.Height <= 0 || facts.FPS < 0) {
				t.Fatalf("%s: check passed %+v", preset, facts)
			}
			if preset == media.PresetAudioAAC && facts.AudioIndex < 0 {
				t.Fatalf("%s: check passed %+v", preset, facts)
			}
		}
	})
}

// needChildren skips a test that starts processes where runChild does
// not (procs_other.go): the handler runs only on Linux.
func needChildren(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("runChild is Linux-only")
	}
}

// TestProbeArgs: ffprobe runs with the demuxer forced, the protocol and
// decoder allow-lists, drefs off for mov, -loglevel error (preflight
// F19: no source metadata reaches stderr) and the fixed input path, and
// with an environment of its own.
func TestProbeArgs(t *testing.T) {
	needChildren(t)
	t.Setenv(media.PayloadEnv, "a payload that must not reach the child")
	cfg, record := fakeConfig(t, "probe-iphone-hevc-hlg-portrait")
	if _, err := probe(context.Background(), cfg, "mov", media.PresetVideo720p); err != nil {
		t.Fatal(err)
	}
	cfg2, record2 := fakeConfig(t, "probe-chrome-webm-opus")
	if _, err := probe(context.Background(), cfg2, "matroska", media.PresetAudioAAC); err != nil {
		t.Fatal(err)
	}
	runs := append(fakeRuns(t, record), fakeRuns(t, record2)...)
	if len(runs) != 3 {
		t.Fatalf("%d ffprobe runs, want 3 (the mov, the webm and its packet pass)", len(runs))
	}
	// No -codec_whitelist (fix 1: ffprobe opens a decoder for every
	// stream and exits on one off the list), no -nostats (ffprobe has
	// none), and -show_entries naming only what parseProbe reads.
	want := func(demuxer string, cfg Config, extra ...string) []string {
		a := []string{"-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file", "-f", demuxer}
		if demuxer == "mov" {
			a = append(a, "-enable_drefs", "0")
		}
		a = append(a, "-max_pixels", "16777216")
		a = append(a, extra...)
		return append(a, "-i", filepath.Join(cfg.Scratch, "in", "source"))
	}
	entries := "format=duration:stream=index,codec_type,codec_name,width,height,sample_aspect_ratio,avg_frame_rate,r_frame_rate,color_transfer,channels,duration:stream_disposition=attached_pic:stream_tags=rotate:stream_side_data=side_data_type,rotation,dv_profile"
	for i, w := range [][]string{
		want("mov", cfg, "-show_entries", entries, "-of", "json"),
		want("matroska", cfg2, "-show_entries", entries, "-of", "json"),
		want("matroska", cfg2, "-select_streams", "0", "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0"),
	} {
		if !slices.Equal(runs[i].Args, w) {
			t.Errorf("run %d args:\n got %q\nwant %q", i, runs[i].Args, w)
		}
		for _, kv := range runs[i].Env {
			if strings.Contains(kv, "payload") {
				t.Errorf("run %d: the child's environment holds %q", i, kv)
			}
		}
	}
	// ffmpeg's input: the same shared options, quiet, no stdin, and the
	// decoder allow-list.
	wantFF := []string{"-hide_banner", "-nostats", "-loglevel", "error", "-nostdin",
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-max_pixels", "16777216",
		"-codec_whitelist", "h264,hevc,vp8,vp9,av1,libdav1d,aac,opus,libopus,vorbis,libvorbis,mp3,mp3float,flac,pcm_u8,pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be,pcm_s32le,pcm_s32be,pcm_f32le,pcm_f32be,pcm_f64le,pcm_f64be,pcm_alaw,pcm_mulaw",
		"-i", filepath.Join(cfg.Scratch, "in", "source")}
	if got := ffmpegInputArgs(cfg, "mov"); !slices.Equal(got, wantFF) {
		t.Errorf("ffmpegInputArgs:\n got %q\nwant %q", got, wantFF)
	}
	if maxDecodePixels != media.MaxSide*media.MaxSide || maxDecodePixels <= media.MaxPixels {
		t.Errorf("maxDecodePixels = %d", maxDecodePixels)
	}
}

// TestPacketPassStreamFollowsThePreset (Astra P2, Fable): with no
// duration in the header, the packet pass reads the audio stream under
// audio-aac and the video stream under video-720p.
func TestPacketPassStreamFollowsThePreset(t *testing.T) {
	needChildren(t)
	for _, c := range []struct{ preset, stream string }{{media.PresetAudioAAC, "1"}, {media.PresetVideo720p, "0"}} {
		cfg, record := fakeConfig(t, "probe-av-no-duration")
		if _, err := probe(context.Background(), cfg, "matroska", c.preset); err != nil {
			t.Fatalf("%s: %v", c.preset, err)
		}
		runs := fakeRuns(t, record)
		if len(runs) != 2 {
			t.Fatalf("%s: %d runs", c.preset, len(runs))
		}
		i := slices.Index(runs[1].Args, "-select_streams")
		if i < 0 || runs[1].Args[i+1] != c.stream {
			t.Errorf("%s: packet pass %q, want stream %s", c.preset, runs[1].Args, c.stream)
		}
	}
}

// TestParseProbeAudioIgnoresVideo (Astra P2, Fable): under audio-aac
// the video stream is not read at all: a malformed frame rate, a
// negative size or a longer duration on it changes nothing. Under
// video-720p the same answer is refused. Streams neither preset takes
// are never validated.
func TestParseProbeAudioIgnoresVideo(t *testing.T) {
	j := []byte(`{"streams":[` +
		`{"index":0,"codec_type":"video","codec_name":"h264","width":-1,"height":2,"avg_frame_rate":"thirty","duration":"9.0"},` +
		`{"index":1,"codec_type":"audio","codec_name":"opus","channels":2,"duration":"3.0"},` +
		`{"index":2,"codec_type":"data","width":-5,"channels":-1}],"format":{}}`)
	f, err := parseProbe(j, media.PresetAudioAAC)
	if err != nil {
		t.Fatalf("audio-aac: %v", err)
	}
	if want := (probeFacts{VideoIndex: -1, AudioIndex: 1, AudioCodec: "opus", Channels: 2, DurationMS: 3000}); f != want {
		t.Errorf("audio-aac: %+v, want %+v", f, want)
	}
	if _, err := parseProbe(j, media.PresetVideo720p); err == nil {
		t.Error("video-720p accepted a negative width and a malformed frame rate")
	}
	// Unequal stream durations, no header: video-720p takes the longest
	// taken stream, audio-aac the audio's.
	j = []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"duration":"1.0"},` +
		`{"index":1,"codec_type":"audio","codec_name":"aac","duration":"3.0"},{"index":2,"codec_type":"subtitle","duration":"99.0"}],"format":{}}`)
	for preset, want := range map[string]int64{media.PresetAudioAAC: 3000, media.PresetVideo720p: 3000} {
		if f, err := parseProbe(j, preset); err != nil || f.DurationMS != want {
			t.Errorf("%s: %d, %v; want %d", preset, f.DurationMS, err, want)
		}
	}
	j = []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":2,"height":2,"duration":"5.0"},` +
		`{"index":1,"codec_type":"audio","codec_name":"aac","duration":"3.0"}],"format":{}}`)
	for preset, want := range map[string]int64{media.PresetAudioAAC: 3000, media.PresetVideo720p: 5000} {
		if f, err := parseProbe(j, preset); err != nil || f.DurationMS != want {
			t.Errorf("%s: %d, %v; want %d", preset, f.DurationMS, err, want)
		}
	}
	if _, err := parseProbe(j, "video-4k"); err == nil {
		t.Error("an unknown preset parsed")
	}
}

// TestDurationFromPacketsWhenTheHeaderHasNone (Review Focus 3): a
// Chrome MediaRecorder WebM with no duration anywhere in its header
// gets one from a second ffprobe pass over the chosen stream's packets,
// the largest pts+duration (a packet without a duration counts its pts;
// lines that do not parse are skipped), and converts.
func TestDurationFromPacketsWhenTheHeaderHasNone(t *testing.T) {
	needChildren(t)
	cfg, record := fakeConfig(t, "probe-chrome-webm-opus")
	f, err := probe(context.Background(), cfg, "matroska", media.PresetAudioAAC)
	if err != nil {
		t.Fatal(err)
	}
	// The last packet, "0.994000,0.020000," (it carries side data): 1.014 s.
	if f.DurationMS != 1014 {
		t.Errorf("DurationMS = %d, want 1014", f.DurationMS)
	}
	if err := check(f, media.PresetAudioAAC, limitsFor(media.PresetAudioAAC)); err != nil {
		t.Errorf("check: %v, want it to convert", err)
	}
	if n := len(fakeRuns(t, record)); n != 2 {
		t.Errorf("%d ffprobe runs, want 2", n)
	}
	// A source whose header has a duration gets one pass only.
	cfg, record = fakeConfig(t, "probe-wav-mono")
	if _, err := probe(context.Background(), cfg, "wav", media.PresetAudioAAC); err != nil {
		t.Fatal(err)
	}
	if n := len(fakeRuns(t, record)); n != 1 {
		t.Errorf("%d ffprobe runs for a source with a duration, want 1", n)
	}
}

// TestPacketDuration: the packet pass's parser.
func TestPacketDuration(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int64
	}{
		{"0.000000,0.020000\n1.000000,0.020000\n", 1020},
		{"1.0,N/A\n0.5,0.1\n", 1000},
		{"-0.021333,0.021333\n0.000000,0.021333\n", 22},
		{"garbage\n2.0,0.5\nNaN,1\n1e9,1\n", 2500},
		{"2.0,0.5", 2500}, // no final newline
		{"3.0,0.25,side\n", 3250},
		{"0.994000,0.020000,\n", 1014},                     // a packet with side data (Debian 7.1.5)
		{strings.Repeat("9", 300) + ",1\n1.0,0.0\n", 1000}, // an overlong line is skipped
		{"", 0},
		{"N/A,N/A\n", 0},
	} {
		var p packetMax
		if _, err := p.Write([]byte(c.in)); err != nil {
			t.Fatal(err)
		}
		if got := p.result(); got != c.want {
			t.Errorf("%q: %d, want %d", c.in, got, c.want)
		}
	}
	// Written a byte at a time, the same.
	var p packetMax
	for _, b := range []byte("0.5,0.5\n7.25,0.75\n") {
		_, _ = p.Write([]byte{b})
	}
	if got := p.result(); got != 8000 {
		t.Errorf("bytewise: %d, want 8000", got)
	}
}

// TestProbeFailuresAreUnreadable: ffprobe failing, its output past
// 1 MiB or not JSON, and a header without a duration whose packets give
// none, are each unreadable. A missing ffprobe is engine_failed.
func TestProbeFailuresAreUnreadable(t *testing.T) {
	needChildren(t)
	for _, scenario := range []string{"fail", "flood", "env", "probe-chrome-webm-opus-nopackets"} {
		cfg, _ := fakeConfig(t, scenario)
		if scenario == "probe-chrome-webm-opus-nopackets" {
			// The JSON of the webm, whose packet pass then fails.
			cfg.extraEnv = []string{fakeEnv + "=probe-chrome-webm-opus", fakeNoPacketsEnv + "=1"}
		}
		if _, err := probe(context.Background(), cfg, "matroska", media.PresetAudioAAC); codeOf(err) != media.CodeUnreadable {
			t.Errorf("%s: %s, want unreadable", scenario, codeOf(err))
		}
	}
	cfg, _ := fakeConfig(t, "probe-wav-mono")
	cfg.FFprobe = filepath.Join(t.TempDir(), "no-ffprobe")
	if _, err := probe(context.Background(), cfg, "wav", media.PresetAudioAAC); codeOf(err) != media.CodeEngineFailed {
		t.Errorf("missing ffprobe: %s, want engine_failed", codeOf(err))
	}
}

// TestProbeTimeoutIsUnreadable: an ffprobe that never finishes is
// stopped at the probe's timeout (60 s; 100 ms here) and is unreadable.
// The task itself ending is not the probe's failure: it answers the
// context's error.
func TestProbeTimeoutIsUnreadable(t *testing.T) {
	needChildren(t)
	if probeTimeout != 60*time.Second {
		t.Errorf("probeTimeout = %s, want 60 s (spec §6)", probeTimeout)
	}
	cfg, _ := fakeConfig(t, "block")
	cfg.probeTimeout = 100 * time.Millisecond
	var logs []string
	cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	start := time.Now()
	_, err := probe(context.Background(), cfg, "mov", media.PresetVideo720p)
	if codeOf(err) != media.CodeUnreadable {
		t.Errorf("timeout: %s, want unreadable", codeOf(err))
	}
	if !slices.Equal(logs, []string{"codec: ffprobe did not finish in time"}) {
		t.Errorf("timeout logs %q", logs)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("probe took %s to stop a blocked ffprobe", d)
	}

	cfg.probeTimeout = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := probe(ctx, cfg, "mov", media.PresetVideo720p); done <- err }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("task stopped: %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("probe did not return within 10 s of its context ending")
	}
}

// TestProbeLogsTheStderrTail: a failing ffprobe's stderr reaches the
// log on one line, quoted, its last 4 KiB only.
func TestProbeLogsTheStderrTail(t *testing.T) {
	needChildren(t)
	cfg, _ := fakeConfig(t, "noisy")
	var logs []string
	cfg.Logf = func(format string, args ...any) { logs = append(logs, strings.TrimSpace(fmt.Sprintf(format, args...))) }
	if _, err := probe(context.Background(), cfg, "mov", media.PresetVideo720p); codeOf(err) != media.CodeUnreadable {
		t.Fatalf("%s, want unreadable", codeOf(err))
	}
	if len(logs) != 1 {
		t.Fatalf("logs %q, want one line", logs)
	}
	l := logs[0]
	if strings.Contains(l, "\n") || len(l) > probeLogTail*2+100 || len(l) < probeLogTail {
		t.Errorf("log line: %d bytes, newline %v", len(l), strings.Contains(l, "\n"))
	}
	if !strings.Contains(l, "line 0999") || strings.Contains(l, "line 0000") {
		t.Errorf("the tail is not the end of stderr: %.200q", l)
	}
}

// TestRunInspectsTheSource: Run sniffs the downloaded source and probes
// and checks it. A source that is not a family is unsupported_container
// and ffprobe never runs; a bomb is source_dimensions.
func TestRunInspectsTheSource(t *testing.T) {
	needChildren(t)
	for _, c := range []struct {
		name, scenario string
		head           []byte
		want           string
		probes         int
	}{
		{"a pdf", "probe-h264-4k60", []byte("%PDF-1.7\n"), "codec: failed: unsupported_container", 0},
		{"an mp3 under video-720p", "probe-mp3-cover-art", headID3, "codec: failed: unsupported_container", 0},
		{"a bomb", "probe-bomb-30000", headMP4, "codec: failed: source_dimensions", 1},
		{"cover art only", "probe-m4a-cover-art", headM4A, "codec: failed: no_video", 1},
		// Inspection passes, so the encode begins (and cannot start).
		{"a good 4K60", "probe-h264-4k60", headMP4, "codec: child process: cannot start /nonexistent/ffmpeg: fork/exec /nonexistent/ffmpeg: no such file or directory", 1},
	} {
		h := newHarness(t)
		data := append(append([]byte(nil), c.head...), randomBytes(t, 1024)...)
		p := h.s.payload(t, media.PresetVideo720p, data, mib)
		p.Limits.MaxHiMS = 1800000
		fc, record := fakeConfig(t, c.scenario)
		cfg := h.cfg
		cfg.Scratch = t.TempDir()
		cfg.FFprobe, cfg.extraEnv = fc.FFprobe, fc.extraEnv
		cfg.FFmpeg = "/nonexistent/ffmpeg"
		if code := Run(context.Background(), cfg, marshal(t, p)); code != media.ExitFailed {
			t.Errorf("%s: Run = %d", c.name, code)
		}
		if logs := h.Logs(); !slices.Contains(logs, c.want) {
			t.Errorf("%s: logs %q, want %q", c.name, logs, c.want)
		}
		if n := len(fakeRuns(t, record)); n != c.probes {
			t.Errorf("%s: ffprobe ran %d times, want %d", c.name, n, c.probes)
		}
	}
}

// TestCodecWhitelistMatchesTheChecks: every codec check accepts
// decodes under the decoder allow-list (codec names, which name the
// decoders here except mp3float, libdav1d, libopus and libvorbis).
func TestCodecWhitelistMatchesTheChecks(t *testing.T) {
	list := strings.Split(codecWhitelist, ",")
	for name := range videoCodecs {
		if !slices.Contains(list, name) {
			t.Errorf("video codec %s is not in the decoder allow-list", name)
		}
	}
	for name := range audioCodecs {
		if !slices.Contains(list, name) {
			t.Errorf("audio codec %s is not in the decoder allow-list", name)
		}
	}
	for _, name := range list {
		if strings.HasPrefix(name, "pcm_") && !audioCodecs[name] {
			t.Errorf("allow-listed %s is refused by check", name)
		}
	}
	if _, err := os.Stat("testdata/probe/provenance.txt"); err != nil {
		t.Errorf("the fixtures' provenance is not recorded: %v", err)
	}
}

// TestSourceFactsNameHDR (spec §11 A7): the result's source facts say
// whether the video is HDR, on a refusal and on a success, so the console
// can name the HDR maximum; an SDR video and an audio job say nothing.
func TestSourceFactsNameHDR(t *testing.T) {
	hdr := goodVideo()
	hdr.HDR, hdr.VideoCodec = true, "hevc"
	if s := errorFacts(hdr, media.PresetVideo720p); s == nil || !s.HDR {
		t.Errorf("errorFacts of an HDR video: %+v", s)
	}
	if s := sourceFacts(hdr, media.PresetVideo720p, 1000); !s.HDR {
		t.Errorf("sourceFacts of an HDR video: %+v", s)
	}
	if s := sourceFacts(goodVideo(), media.PresetVideo720p, 1000); s.HDR {
		t.Errorf("sourceFacts of an SDR video: %+v", s)
	}
	if s := sourceFacts(hdr, media.PresetAudioAAC, 1000); s.HDR {
		t.Errorf("sourceFacts of an audio job: %+v", s)
	}
	// The probe JSON of an HLG 1080p source over the HDR maximum, through
	// the handler's own failure construction.
	probe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1","color_transfer":"arib-std-b67"}],"format":{"duration":"4800.000000"}}`)
	l := limitsFor(media.PresetVideo720p)
	l.MaxHDRMS = 4500000
	r, refused := ProbeFailure(testExec, media.PresetVideo720p, l, probe)
	if !refused || r.Error != media.CodeSourceTooLong || r.Source == nil || !r.Source.HDR {
		t.Fatalf("ProbeFailure = %+v, %v", r, refused)
	}
}
