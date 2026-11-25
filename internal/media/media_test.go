package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestJobIDVector(t *testing.T) {
	sum := sha256.Sum256([]byte("v1\x00uploads/a1b2.mov\x009b2cf535f27731c974343645a3985328\x00video-720p\x00short\x00"))
	want := hex.EncodeToString(sum[:16])
	got := JobID("uploads/a1b2.mov", "9b2cf535f27731c974343645a3985328", "video-720p", "short")
	if got != want {
		t.Fatalf("JobID = %s, want %s", got, want)
	}
	if len(got) != 32 {
		t.Fatalf("JobID is %d characters, want 32", len(got))
	}
	if long := JobID("uploads/a1b2.mov", "9b2cf535f27731c974343645a3985328", "video-720p", "long"); long == got {
		t.Fatal("the class does not change the job id")
	}
}

// TestJobIDAndPrefixWithMultipartETag (Review Focus 2): a multipart ETag
// is used unquoted and unchanged. Grants.Head answers ETags unquoted by
// contract, so no normaliser sits between (pre-flight F14).
func TestJobIDAndPrefixWithMultipartETag(t *testing.T) {
	const etag = "9b2cf535f27731c974343645a3985328-12"
	const e = "0123456789abcdef0123456789abcdef"
	if got, want := OutputPrefix("uploads/x.mov", etag, "video-720p", e), "derived/uploads/x.mov/9b2cf535f27731c974343645a3985328-12/video-720p/"+e+"/"; got != want {
		t.Fatalf("OutputPrefix = %q, want %q", got, want)
	}
	sum := sha256.Sum256([]byte("v1\x00uploads/x.mov\x00" + etag + "\x00video-720p\x00short\x00"))
	if got := JobID("uploads/x.mov", etag, "video-720p", "short"); got != hex.EncodeToString(sum[:16]) {
		t.Fatalf("JobID over a multipart ETag = %s", got)
	}
	if JobID("uploads/x.mov", `"`+etag+`"`, "video-720p", "short") == JobID("uploads/x.mov", etag, "video-720p", "short") {
		t.Fatal("a quoted ETag gives the same id; quotes must reach the hash unchanged")
	}
	if got := ResultKey(e); got != "media-results/"+e+".json" {
		t.Fatalf("ResultKey = %q", got)
	}
}

func TestNewExecutionID(t *testing.T) {
	a, err := NewExecutionID()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewExecutionID()
	if !isExecution(a) || !isExecution(b) || a == b {
		t.Fatalf("execution ids %q, %q", a, b)
	}
}

func TestValidKey(t *testing.T) {
	for _, k := range []string{
		"uploads/a1b2.mov",
		"uploads/IMG 0001 (1).MOV",
		"uploads/vidéo.mov",
		"uploads/vidéo.mov",
		"a+b%20c.mov",
		strings.Repeat("a", 512),
	} {
		if !ValidKey(k) {
			t.Errorf("ValidKey(%q) = false, want true", k)
		}
	}
	for _, k := range []string{
		"",
		strings.Repeat("a", 513),
		"a\x00b",
		"a\x7fb",
		"a\nb",
		"derived/x",
		"x/../y",
		"x/../derived/y.mov",
		"./x",
		"x/.",
		"\xff\xfe.mov",
	} {
		if ValidKey(k) {
			t.Errorf("ValidKey(%q) = true, want false", k)
		}
	}
}

func TestPickClass(t *testing.T) {
	for _, c := range []struct {
		preset, requested string
		bytes             int64
		want              string
	}{
		{PresetVideo720p, "", 1 << 30, ClassShort},
		{PresetVideo720p, "", 1<<30 + 1, ClassLong},
		{PresetVideo720p, ClassLong, 1, ClassLong},
		{PresetVideo720p, ClassShort, 2 << 30, ClassLong},
		{PresetAudioAAC, "", 256 << 20, ClassShort},
		{PresetAudioAAC, "", 256<<20 + 1, ClassLong},
		{"gif", "", 1, ""},
	} {
		if got := PickClass(c.preset, c.requested, c.bytes); got != c.want {
			t.Errorf("PickClass(%s, %q, %d) = %q, want %q", c.preset, c.requested, c.bytes, got, c.want)
		}
	}
}

func TestClassTable(t *testing.T) {
	l := DefaultLimits()
	for _, c := range []struct {
		key               ClassKey
		cpu, mem          int
		deadline, granted time.Duration
		hi                bool
	}{
		// Above 1080p converts on the long video class only (spec §11 A7):
		// at 4 vCPU 4K HDR ran at 0.27 times real time.
		{ClassKey{PresetVideo720p, ClassShort}, 4096, 8192, 15 * time.Minute, 10 * time.Minute, false},
		{ClassKey{PresetVideo720p, ClassLong}, 16384, 32768, 50 * time.Minute, 3 * time.Hour, true},
		{ClassKey{PresetAudioAAC, ClassShort}, 1024, 2048, 10 * time.Minute, 2 * time.Hour, false},
		{ClassKey{PresetAudioAAC, ClassLong}, 2048, 4096, 50 * time.Minute, 8 * time.Hour, false},
	} {
		s, ok := Class(c.key)
		if !ok || s.Key != c.key || s.CPU != c.cpu || s.MemoryMiB != c.mem || s.Deadline != c.deadline || s.TakesAbove1080p != c.hi {
			t.Errorf("Class(%s) = %+v, %v", c.key, s, ok)
		}
		if s.Deadline > MaxDeadline {
			t.Errorf("%s deadline %s is over %s", c.key, s.Deadline, MaxDeadline)
		}
		if got := l.Granted(c.key); got != c.granted {
			t.Errorf("Granted(%s) = %s, want %s", c.key, got, c.granted)
		}
	}
	if _, ok := Class(ClassKey{PresetVideo720p, "medium"}); ok {
		t.Error("an unknown class has a row")
	}
	if got := (ClassKey{PresetVideo720p, ClassShort}).String(); got != "video-720p/short" {
		t.Errorf("String = %q", got)
	}
}

func TestPresetFacts(t *testing.T) {
	// Paul's option A, 2026-11-20 (spec §11 A7): a minute of video above
	// 1080p counts twice.
	for _, c := range []struct {
		preset string
		hi     bool
		want   int64
	}{
		{PresetVideo720p, false, 10}, {PresetVideo720p, true, 20},
		{PresetAudioAAC, false, 1}, {PresetAudioAAC, true, 1},
		{"x", false, 0}, {"x", true, 0},
	} {
		if got := WeightTenths(c.preset, c.hi); got != c.want {
			t.Errorf("WeightTenths(%s, above 1080p %v) = %d, want %d", c.preset, c.hi, got, c.want)
		}
	}
	if got := OutputNames(PresetVideo720p); !reflect.DeepEqual(got, []string{"video.mp4", "video.m3u8", "poster.jpg"}) {
		t.Errorf("video outputs %v", got)
	}
	if got := OutputNames(PresetAudioAAC); !reflect.DeepEqual(got, []string{"audio.mp4", "audio.m3u8", "peaks.json"}) {
		t.Errorf("audio outputs %v", got)
	}
	for name, want := range map[string]string{
		"video.mp4": "video/mp4", "audio.mp4": "audio/mp4",
		"video.m3u8": "application/vnd.apple.mpegurl", "audio.m3u8": "application/vnd.apple.mpegurl",
		"poster.jpg": "image/jpeg", "peaks.json": "application/json", "other.bin": "",
	} {
		if got := ContentType(name); got != want {
			t.Errorf("ContentType(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestParseLimits(t *testing.T) {
	got, err := ParseLimits("")
	if err != nil {
		t.Fatal(err)
	}
	want := Limits{
		VideoMax: 3 * time.Hour, VideoMaxHDR: 75 * time.Minute, VideoMaxHi: 30 * time.Minute, VideoBytes: 40 << 30,
		AudioMax: 8 * time.Hour, AudioBytes: 10 << 30, AccountMinutes: 0,
		Short: 6, Long: 2, AccountShort: 2, AccountLong: 1, AccountActive: 20,
		PerMinute: 30, Burst: 10, Queue: 200,
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	two, err := ParseLimits("video_max=1h,audio_bytes=5GiB")
	if err != nil {
		t.Fatal(err)
	}
	w2 := want
	w2.VideoMax, w2.AudioBytes = time.Hour, 5<<30
	if two != w2 {
		t.Fatalf("overrides = %+v, want %+v", two, w2)
	}
	all, err := ParseLimits("video_max=90m, video_max_hdr=45m, video_max_hi=20m,video_bytes=512MiB,audio_max=4h,audio_bytes=1048576,account_minutes=600,short=4,long=1,account_short=3,account_long=2,account_active=5,per_minute=6,burst=2,queue=50")
	if err != nil {
		t.Fatal(err)
	}
	wAll := Limits{VideoMax: 90 * time.Minute, VideoMaxHDR: 45 * time.Minute, VideoMaxHi: 20 * time.Minute, VideoBytes: 512 << 20, AudioMax: 4 * time.Hour, AudioBytes: 1 << 20, AccountMinutes: 600, Short: 4, Long: 1, AccountShort: 3, AccountLong: 2, AccountActive: 5, PerMinute: 6, Burst: 2, Queue: 50}
	if all != wAll {
		t.Fatalf("every key = %+v, want %+v", all, wAll)
	}
	for _, bad := range []string{"bogus=1", "short=0", "video_max=1h,video_max=2h", "video_max_hdr=0s", "video_bytes=-1", "account_minutes=-1", "video_max=0s", "video_max", "queue=x", "audio_bytes=3TiB"} {
		if _, err := ParseLimits(bad); err == nil {
			t.Errorf("ParseLimits(%q) = nil error", bad)
		}
	}
	if l, err := ParseLimits("account_minutes=0"); err != nil || l.AccountMinutes != 0 {
		t.Errorf("account_minutes=0: %+v, %v", l, err)
	}
	if want.MaxBytes(PresetVideo720p) != 40<<30 || want.MaxBytes(PresetAudioAAC) != 10<<30 || want.MaxBytes("x") != 0 {
		t.Error("MaxBytes")
	}
}

// TestMaxDuration: 3 hours for SDR up to 1080p (spec §11 A9, Paul
// 2026-11-25: a LiveKit Cloud recording is up to 3 hours a file), 75
// minutes for HDR up to 1080p (the spike's 1080p HDR ran at 2.71 times
// real time on the long class, spec §11 A7), 30 minutes above 1080p
// whatever the transfer.
func TestMaxDuration(t *testing.T) {
	l := DefaultLimits()
	for _, c := range []struct {
		preset string
		w, h   int
		hdr    bool
		want   time.Duration
	}{
		{PresetVideo720p, 1920, 1080, false, 3 * time.Hour},
		{PresetVideo720p, 1080, 1920, false, 3 * time.Hour},
		{PresetVideo720p, 1280, 720, false, 3 * time.Hour},
		{PresetVideo720p, 1920, 1080, true, 75 * time.Minute},
		{PresetVideo720p, 1080, 1920, true, 75 * time.Minute},
		{PresetVideo720p, 2560, 1440, false, 30 * time.Minute},
		{PresetVideo720p, 1440, 2560, false, 30 * time.Minute},
		{PresetVideo720p, 3840, 2160, true, 30 * time.Minute},
		{PresetVideo720p, 1921, 800, false, 30 * time.Minute},
		{PresetAudioAAC, 0, 0, false, 8 * time.Hour},
		{PresetAudioAAC, 0, 0, true, 8 * time.Hour},
	} {
		if got := l.MaxDuration(c.preset, c.w, c.h, c.hdr); got != c.want {
			t.Errorf("MaxDuration(%s, %dx%d, hdr %v) = %s, want %s", c.preset, c.w, c.h, c.hdr, got, c.want)
		}
	}
	// An HDR maximum over the SDR one is held to it.
	short := l
	short.VideoMax = time.Hour
	if got := short.MaxDuration(PresetVideo720p, 1920, 1080, true); got != time.Hour {
		t.Errorf("HDR maximum with video_max=1h: %s, want 1h", got)
	}
	if got := short.MaxHDR(); got != time.Hour {
		t.Errorf("MaxHDR with video_max=1h: %s, want 1h", got)
	}
	if got := l.MaxHDR(); got != 75*time.Minute {
		t.Errorf("MaxHDR: %s, want 75m", got)
	}
}

// TestDefaultMaximumsFitTheLongClass (spec §11 A9): each default video
// maximum against the spike's measurements on the long class at medium
// (docs/superpowers/reviews/2026-11-16-media-conversion-spike.md, Task 5),
// so raising one past what the engine converts in its window fails here.
//
// First plan 1 Task 5 Step 4's rule, D = (40 min - t_start - S/B) x v
// rounded down to 15 minutes, with t_start the p95 start (31.7 s), B the
// p5 download (95.3 MB/s), S the video size maximum and v the cell's
// speed. At the slower 1080p SDR run, the 30 GiB source at 5.42 times
// real time, the rule gives 165 minutes, so 3 hours rest on the 1-hour
// run's 5.85 for the rule (A9).
//
// Then the whole run at each cell's slowest speed against the window the
// engine gives it: the download, the probe at its own 60 s bound (spec
// §6), the encode, the media file's upload at the output ceiling
// (2,500 kbit/s of video plus 128 kbit/s of audio, sent at B) and 30 s
// for the poster, the playlist and the three small PUTs, against the
// class's deadline held to MaxDeadline and the grant's expiry less the
// stop grace (DeadlineSleep), with the grant minted 60 s of call bounds
// and t_start before the deadline container starts.
func TestDefaultMaximumsFitTheLongClass(t *testing.T) {
	l := DefaultLimits()
	const (
		budget = 40 * time.Minute
		start  = 31700 * time.Millisecond
		bps    = 95.3e6 // bytes a second
		probe  = 60 * time.Second
		rest   = 30 * time.Second
		calls  = 60 * time.Second // the presign and RunTask between the mint and the start
	)
	secs := func(bytes float64) time.Duration { return time.Duration(bytes / bps * float64(time.Second)) }
	download := secs(float64(l.VideoBytes))
	rule := func(v float64) time.Duration {
		d := time.Duration(float64(budget-start-download) * v)
		return d - d%(15*time.Minute)
	}
	long, _ := Class(ClassKey{PresetVideo720p, ClassLong})
	window := func(maxDeadline, grant time.Duration) time.Duration {
		mint := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
		return DeadlineSleep(mint.Add(calls+start), min(long.Deadline, maxDeadline), mint.Add(grant))
	}
	required := func(max time.Duration, v float64) time.Duration {
		out := (2500e3 + 128e3) / 8 * max.Seconds()
		if out >= MaxPutBytes {
			t.Errorf("%s at the bitrate ceiling is %.0f bytes, over one PUT's %d", max, out, int64(MaxPutBytes))
		}
		return download + probe + time.Duration(float64(max)/v) + secs(out) + rest
	}
	for _, c := range []struct {
		name       string
		max        time.Duration
		rule, slow float64
	}{
		{"SDR up to 1080p", l.VideoMax, 5.85, 5.42},
		{"HDR up to 1080p", l.MaxHDR(), 2.71, 2.71},
		{"above 1080p", l.VideoMaxHi, 1.20, 1.20},
	} {
		if got := rule(c.rule); got < c.max {
			t.Errorf("%s: the plan's rule at %.2f times real time gives %s, under the %s maximum", c.name, c.rule, got, c.max)
		}
		if need, w := required(c.max, c.slow), window(MaxDeadline, GrantLifetime); need > w {
			t.Errorf("%s: %s at %.2f needs %s from the deadline container's start, and the engine allows %s", c.name, c.max, c.slow, need, w)
		}
	}
	// The window check bites: 3 hours of SDR at 5.42 need about 42.8
	// minutes, so a 40-minute deadline cap, or a grant that expires 42
	// minutes after its mint, leaves too little.
	need := required(l.VideoMax, 5.42)
	for _, c := range []struct {
		name               string
		maxDeadline, grant time.Duration
	}{
		{"a 40-minute deadline cap", 40 * time.Minute, GrantLifetime},
		{"a 42-minute grant", MaxDeadline, 42 * time.Minute},
	} {
		if w := window(c.maxDeadline, c.grant); need <= w {
			t.Errorf("%s leaves %s and 3 hours of SDR need %s: the window check cannot fail", c.name, w, need)
		}
	}
}

func TestEphemeralGiB(t *testing.T) {
	for _, c := range []struct {
		bytes int64
		want  int
	}{
		{0, 0},
		{12 << 30, 0},
		{12<<30 + 1, 21},
		{40 << 30, 48},
		{1 << 40, 200},
	} {
		if got := EphemeralGiB(c.bytes); got != c.want {
			t.Errorf("EphemeralGiB(%d) = %d, want %d", c.bytes, got, c.want)
		}
	}
}

func TestDeadlineSleepTable(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 11, 16, h, m, s, 0, time.UTC) }
	for _, c := range []struct {
		start    time.Time
		deadline time.Duration
		expiry   time.Time
		want     time.Duration
	}{
		{at(12, 0, 0), 50 * time.Minute, at(13, 0, 0), 50 * time.Minute},
		{at(12, 0, 0), 50 * time.Minute, at(12, 40, 0), 39*time.Minute + 30*time.Second},
		{at(12, 0, 0), 50 * time.Minute, at(12, 0, 20), -10 * time.Second},
		// spec §5.5's PENDING case: granted at 12:00 (expiry 13:00), the
		// timer starts at 12:12, so the task ends by 12:59:30.
		{at(12, 12, 0), 50 * time.Minute, at(12, 0, 0).Add(GrantLifetime), 47*time.Minute + 30*time.Second},
	} {
		got := DeadlineSleep(c.start, c.deadline, c.expiry)
		if got != c.want {
			t.Errorf("DeadlineSleep(%s, %s, %s) = %s, want %s", c.start.Format("15:04:05"), c.deadline, c.expiry.Format("15:04:05"), got, c.want)
		}
	}
	if end := at(12, 12, 0).Add(DeadlineSleep(at(12, 12, 0), 50*time.Minute, at(13, 0, 0))); !end.Equal(at(12, 59, 30)) {
		t.Errorf("the PENDING task ends at %s, want 12:59:30", end.Format("15:04:05"))
	}
}

func TestClassifyStop(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, c := range []struct {
		result          string
		codec, deadline *int
		want            string
	}{
		{"no_video", n(1), n(143), "no_video"},
		{"bogus", n(1), n(143), "engine_failed"},
		{"", n(75), n(143), "grant_expired"},
		{"", n(137), n(0), "deadline_exceeded"},
		{"", n(2), n(143), "engine_failed"},
		{"", nil, nil, "engine_failed"},
		{"retired", n(1), n(143), "engine_failed"},
	} {
		if got := ClassifyStop(c.result, c.codec, c.deadline); got != c.want {
			t.Errorf("ClassifyStop(%q, …) = %q, want %q", c.result, got, c.want)
		}
	}
}

// TestHandlerCodes: the codes only the console decides are not handler
// codes; every other job code is.
func TestHandlerCodes(t *testing.T) {
	consoleOnly := []string{CodeGrantExpired, CodeDeadlineExceeded, CodeEngineUnavailable, CodeEngineLost, CodeRetired, CodeStoreChanged, CodeStoreWritesDenied}
	handler := []string{CodeUnsupportedContainer, CodeNoVideo, CodeNoAudio, CodeUnsupportedVideoCodec, CodeUnsupportedAudioCodec, CodeSourceDimensions, CodeSourceFrameRate, CodeSourceTooLong, CodeNeedsLongClass, CodeAllowanceExceeded, CodeUnreadable, CodeOutputTooLarge, CodeUnsupportedHDR, CodeSourceChanged, CodeSourceUnreadable, CodeSourceNotFound, CodeSourceTooLarge, CodeEngineFailed}
	for _, c := range consoleOnly {
		if HandlerCodes[c] {
			t.Errorf("%s is a handler code", c)
		}
	}
	for _, c := range handler {
		if !HandlerCodes[c] {
			t.Errorf("%s is not a handler code", c)
		}
	}
	if len(HandlerCodes) != len(handler) {
		t.Errorf("HandlerCodes has %d codes, want %d", len(HandlerCodes), len(handler))
	}
}

func TestParseResult(t *testing.T) {
	const x = "0123456789abcdef0123456789abcdef"
	good := func() Result {
		return Result{
			V: 1, Execution: x,
			Source: &SourceFacts{DurationMS: 120000, Width: 1920, Height: 1080, VideoCodec: "h264", AudioCodec: "aac"},
			FFmpeg: "7.1.1",
			Outputs: []OutputFact{
				{Name: "video.mp4", Bytes: 1000, ETag: "9b2cf535f27731c974343645a3985328", ContentType: "video/mp4", Width: 1280, Height: 720},
				{Name: "video.m3u8", Bytes: 200, ETag: "0123456789abcdef0123456789abcdef", ContentType: "application/vnd.apple.mpegurl"},
				{Name: "poster.jpg", Bytes: 300, ETag: "fedcba9876543210fedcba9876543210", ContentType: "image/jpeg", Width: 1280, Height: 720},
			},
		}
	}
	enc := func(r Result) []byte {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	r, err := ParseResult(enc(good()), x, PresetVideo720p)
	if err != nil {
		t.Fatalf("a success result: %v", err)
	}
	if !reflect.DeepEqual(r, good()) {
		t.Fatalf("round trip = %+v", r)
	}
	if r, err := ParseResult([]byte(`{"v":1,"execution":"`+x+`","error":"no_video"}`), x, PresetVideo720p); err != nil || r.Error != "no_video" {
		t.Fatalf("a handler error result: %+v, %v", r, err)
	}
	// An error result carries the probe's facts when the probe ran (branch
	// review round 1, P2-3): the console names a maximum from them, so they
	// are held to the same shapes as a success result's.
	tooLong := Result{V: 1, Execution: x, Error: CodeSourceTooLong,
		Source: &SourceFacts{DurationMS: 2400000, Width: 3840, Height: 2160, VideoCodec: "hevc", AudioCodec: "aac"}}
	if r, err := ParseResult(enc(tooLong), x, PresetVideo720p); err != nil || !reflect.DeepEqual(r, tooLong) {
		t.Fatalf("an error result with source facts: %+v, %v", r, err)
	}
	for name, f := range map[string]func(*Result){
		"source over MaxSide":         func(r *Result) { r.Source.Width = MaxSide + 1 },
		"source width without height": func(r *Result) { r.Source.Height = 0 },
		"unknown video codec":         func(r *Result) { r.Source.VideoCodec = "mjpeg" },
		"unknown audio codec":         func(r *Result) { r.Source.AudioCodec = "<b>" },
		"version with markup":         func(r *Result) { r.FFmpeg = "<b>7</b>" },
	} {
		r := tooLong
		r.Source = &SourceFacts{}
		*r.Source = *tooLong.Source
		f(&r)
		if _, err := ParseResult(enc(r), x, PresetVideo720p); err == nil {
			t.Errorf("an error result with %s: accepted", name)
		}
	}

	bad := map[string][]byte{}
	r1 := good()
	r1.Execution = "ffffffffffffffffffffffffffffffff"
	bad["wrong execution"] = enc(r1)
	r2 := good()
	r2.V = 2
	bad["version 2"] = enc(r2)
	r3 := good()
	r3.Error = "bogus"
	bad["unknown error code"] = enc(r3)
	r3b := good()
	r3b.Error = "engine_lost"
	bad["console-only error code"] = enc(r3b)
	r4 := good()
	r4.Outputs = r4.Outputs[:2]
	bad["missing output"] = enc(r4)
	r5 := good()
	r5.Outputs = append(r5.Outputs, OutputFact{Name: "extra.bin", Bytes: 1})
	bad["extra output"] = enc(r5)
	r5b := good()
	r5b.Outputs[2].Name = "video.mp4"
	bad["repeated output"] = enc(r5b)
	r5c := good()
	r5c.Outputs[0].Name = "audio.mp4"
	bad["another preset's output"] = enc(r5c)
	r6 := good()
	r6.Outputs[1].Bytes = 0
	bad["0-byte output"] = enc(r6)
	r7 := good()
	r7.Outputs[0].Bytes = MaxPutBytes + 1
	bad["over-5-GiB output"] = enc(r7)
	r8 := good()
	r8.Source = nil
	bad["no source facts"] = enc(r8)
	// Plan 3 Task 6 fix 1: what the console answers is held to the
	// handler's shapes.
	shape := map[string]func(*Result){
		"version with a space":        func(r *Result) { r.FFmpeg = "7.1 beta" },
		"version with markup":         func(r *Result) { r.FFmpeg = "<b>7</b>" },
		"version of 65 characters":    func(r *Result) { r.FFmpeg = strings.Repeat("7", 65) },
		"unknown video codec":         func(r *Result) { r.Source.VideoCodec = "mjpeg" },
		"unknown audio codec":         func(r *Result) { r.Source.AudioCodec = "pcm_s16le_planar" },
		"source width without height": func(r *Result) { r.Source.Height = 0 },
		"source over MaxSide":         func(r *Result) { r.Source.Width = MaxSide + 1 },
		"negative source height":      func(r *Result) { r.Source.Height = -1 },
		"another content type":        func(r *Result) { r.Outputs[0].ContentType = "text/html" },
		"no content type":             func(r *Result) { r.Outputs[1].ContentType = "" },
		"empty ETag":                  func(r *Result) { r.Outputs[2].ETag = "" },
		"upper-case ETag":             func(r *Result) { r.Outputs[0].ETag = "9B2CF535F27731C974343645A3985328" },
		"quoted ETag":                 func(r *Result) { r.Outputs[0].ETag = `"9b2cf535f27731c974343645a39853"` },
		"31-character ETag":           func(r *Result) { r.Outputs[0].ETag = "9b2cf535f27731c974343645a398532" },
		"multipart ETag":              func(r *Result) { r.Outputs[0].ETag = "9b2cf535f27731c974343645a3985328-2" },
		"output height 0":             func(r *Result) { r.Outputs[0].Height = 0 },
		"output over MaxSide":         func(r *Result) { r.Outputs[2].Width = MaxSide + 1 },
	}
	for name, f := range shape {
		r := good()
		r.Source = &SourceFacts{}
		*r.Source = *good().Source
		f(&r)
		bad[name] = enc(r)
	}
	bad["unknown field"] = []byte(`{"v":1,"execution":"` + x + `","error":"no_video","extra":1}`)
	bad["trailing data"] = append(enc(good()), []byte(` {}`)...)
	// Pad a valid result with trailing spaces to exactly MaxResultBytes+1:
	// it fails on size alone.
	sized := enc(good())
	sized = append(sized, []byte(strings.Repeat(" ", MaxResultBytes+1-len(sized)))...)
	bad["64 KiB + 1 bytes"] = sized
	for name, b := range bad {
		if _, err := ParseResult(b, x, PresetVideo720p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The edges of each bound are accepted.
	edge := good()
	edge.FFmpeg = strings.Repeat("7", 64)
	edge.Source.Width, edge.Source.Height = MaxSide, 1
	edge.Source.VideoCodec, edge.Source.AudioCodec = "av1", "pcm_mulaw"
	edge.Outputs[0].Width, edge.Outputs[0].Height = 1, MaxSide
	if _, err := ParseResult(enc(edge), x, PresetVideo720p); err != nil {
		t.Errorf("a result at the bounds: %v", err)
	}
	none := good()
	none.FFmpeg = ""
	*none.Source = SourceFacts{DurationMS: 1}
	if _, err := ParseResult(enc(none), x, PresetVideo720p); err != nil {
		t.Errorf("a result with no version, codecs or dimensions: %v", err)
	}
	// Exactly MaxResultBytes with the same padding is accepted.
	atLimit := enc(good())
	atLimit = append(atLimit, []byte(strings.Repeat(" ", MaxResultBytes-len(atLimit)))...)
	if _, err := ParseResult(atLimit, x, PresetVideo720p); err != nil {
		t.Errorf("a result of exactly %d bytes: %v", MaxResultBytes, err)
	}
}

// TestReserveAndChargeWeights: a class reserves at the most any source it
// converts can weigh, which is the higher weight only on the long video
// class (the short one refuses a source above 1080p before encoding); a
// settled row is charged at its source's weight, never above its class's
// reservation weight, so the charge never outgrows the reservation.
func TestReserveAndChargeWeights(t *testing.T) {
	for _, c := range []struct {
		key                       ClassKey
		reserve, charge, chargeHi int64
	}{
		{ClassKey{PresetVideo720p, ClassShort}, 10, 10, 10},
		{ClassKey{PresetVideo720p, ClassLong}, 20, 10, 20},
		{ClassKey{PresetAudioAAC, ClassShort}, 1, 1, 1},
		{ClassKey{PresetAudioAAC, ClassLong}, 1, 1, 1},
		{ClassKey{PresetVideo720p, "medium"}, 0, 0, 0},
		{ClassKey{"x", ClassLong}, 0, 0, 0},
	} {
		if got := ReserveWeightTenths(c.key); got != c.reserve {
			t.Errorf("ReserveWeightTenths(%s) = %d, want %d", c.key, got, c.reserve)
		}
		if got := ChargeWeightTenths(c.key, false); got != c.charge {
			t.Errorf("ChargeWeightTenths(%s, 1080p) = %d, want %d", c.key, got, c.charge)
		}
		if got := ChargeWeightTenths(c.key, true); got != c.chargeHi {
			t.Errorf("ChargeWeightTenths(%s, above 1080p) = %d, want %d", c.key, got, c.chargeHi)
		}
		for _, hi := range []bool{false, true} {
			if ChargeWeightTenths(c.key, hi) > ReserveWeightTenths(c.key) {
				t.Errorf("%s charges above its reservation weight (above 1080p %v)", c.key, hi)
			}
		}
	}
}
