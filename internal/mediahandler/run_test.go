//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// fmp4Files are the encodes the ok scenarios write (testdata/fmp4,
// Task 4's fixtures).
//
//go:embed testdata/fmp4/video.mp4 testdata/fmp4/audio.mp4
var fmp4Files embed.FS

// fakeVersion is what the fakes answer to -version.
const (
	fakeVersionLine = "ffmpeg version 7.1.5-0+deb13u1 Copyright (c) 2000-2025 the FFmpeg developers\nbuilt with gcc 14\n"
	fakeVersion     = "7.1.5-0+deb13u1"
)

// fakeJPEG is the poster the ok fakes write: a JPEG's start and end
// markers around a few bytes.
var fakeJPEG = []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 0xff, 0xd9}

// fakePIDFileEnv names the file a hang scenario writes its pid to.
const fakePIDFileEnv = "MEDIA_FAKE_PIDFILE"

func init() {
	// ok-video and ok-audio are ffprobe and ffmpeg for a whole run: the
	// probe answers testdata/probe/ok-av or ok-audio, -version answers
	// fakeVersionLine, and each encode writes Task 4's fixture (or a
	// JPEG, or peaks.raw's samples) to its last argument, which must not
	// exist (ffmpeg without -y). The loudness pass answers I -20, TP -6
	// (gain +4); the output meter TP -3, under the ceiling.
	fakeScenarios["ok-video"] = func(args []string) int { return fakeOK("ok-av", args, nil) }
	fakeScenarios["ok-audio"] = func(args []string) int { return fakeOK("ok-audio", args, nil) }
	// ok-video-hang probes, then writes its pid and waits for the
	// SIGKILL it alone does not ignore, as its video encode.
	fakeScenarios["ok-video-hang"] = func(args []string) int {
		return fakeOK("ok-av", args, func(name string) (int, bool) {
			if name != "video.mp4" {
				return 0, false
			}
			if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
				return 1, true
			}
			return blockForever(), true
		})
	}
	// ok-video-noposter exits 0 having written no poster (no frame).
	fakeScenarios["ok-video-noposter"] = func(args []string) int {
		return fakeOK("ok-av", args, func(name string) (int, bool) { return 0, name == "poster.jpg" })
	}
	// ok-video-poster-link leaves the poster a symlink out of the
	// scratch.
	fakeScenarios["ok-video-poster-link"] = func(args []string) int {
		return fakeOK("ok-av", args, func(name string) (int, bool) {
			if name != "poster.jpg" {
				return 0, false
			}
			return fakeLink("/etc/passwd", args[len(args)-1]), true
		})
	}
}

// fakeOK is the ok scenarios' fake: probe answers the fixture probe,
// and each ffmpeg run is answered by override for its output's name,
// when it answers true, else as ok-video and ok-audio do.
func fakeOK(probe string, args []string, override func(name string) (int, bool)) int {
	switch {
	case slices.Contains(args, "-version"):
		fmt.Print(fakeVersionLine)
		return 0
	case slices.Contains(args, "-of"):
		return fakeProbe(probe, args)
	case slices.Contains(args, "null"):
		if strings.HasSuffix(argAfter(args, "-i"), "/out/audio.mp4") {
			fmt.Fprint(os.Stderr, summary("-16.0", "-3.0"))
		} else {
			fmt.Fprint(os.Stderr, summary("-20.0", "-6.0"))
		}
		return 0
	}
	out := args[len(args)-1]
	name := filepath.Base(out)
	if override != nil {
		if code, ok := override(name); ok {
			return code
		}
	}
	var data []byte
	switch name {
	case "video.mp4", "audio.mp4":
		b, err := fmp4Files.ReadFile("testdata/fmp4/" + name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			return 1
		}
		data = b
	case "poster.jpg":
		data = fakeJPEG
	case peaksRaw:
		data = s16le(fakePeakSamples())
	default:
		fmt.Fprintln(os.Stderr, "fake: an unexpected output")
		return 1
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write(data)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return 1
	}
	return 0
}

// runJobSetup is a harness, a payload for preset whose source is
// Task 4's fixture (so it sniffs as ISO BMFF) and whose grant is the
// 9 s those fixtures were encoded under, and a Config on the fake
// running scenario, recording its runs.
func runJobSetup(t *testing.T, preset, scenario string) (*harness, media.Payload, Config, string) {
	t.Helper()
	h := newHarness(t)
	src := "video.mp4"
	if preset == media.PresetAudioAAC {
		src = "audio.mp4"
	}
	data, err := fmp4Files.ReadFile("testdata/fmp4/" + src)
	if err != nil {
		t.Fatal(err)
	}
	p := h.s.payload(t, preset, data, 8*mib)
	p.Limits.GrantedMS = 9000
	fake, record := fakeConfig(t, scenario)
	cfg := h.cfg
	cfg.Scratch = t.TempDir() // Run prepares it
	cfg.FFmpeg, cfg.FFprobe, cfg.extraEnv = fake.FFmpeg, fake.FFprobe, fake.extraEnv
	return h, p, cfg, record
}

// runFor runs Run with a 30 s bound.
func runFor(t *testing.T, cfg Config, p media.Payload) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return Run(ctx, cfg, marshal(t, p))
}

// requestLine is "METHOD path".
func requestLines(rs []s3Request) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// passKinds names each recorded run: probe, version, meter (the null
// muxer, with its input's name), or the output it wrote.
func passKinds(runs []fakeRun) []string {
	var out []string
	for _, r := range runs {
		switch {
		case slices.Contains(r.Args, "-version"):
			out = append(out, "version")
		case slices.Contains(r.Args, "-of"):
			out = append(out, "probe")
		case slices.Contains(r.Args, "null"):
			out = append(out, "meter "+filepath.Base(argAfter(r.Args, "-i")))
		default:
			out = append(out, filepath.Base(r.Args[len(r.Args)-1]))
		}
	}
	return out
}

// TestRunSuccessWritesResultLast: a whole run of each preset on the
// fakes: the store sees the source's GET, the three outputs' PUTs in
// payload order, then the result's PUT, and nothing else; Run exits 0.
// The result parses with media.ParseResult and says: the converted
// duration clamped to the 9 s grant (the files run 66 ms and 21 ms past
// it: spec A2, preflight F15), the source's facts, ffmpeg's version,
// and each output's size, unquoted ETag and content type as the store
// holds them, with video.mp4's and poster.jpg's dimensions from
// outputSize (F16). The passes run in Task 5's order: for audio, the
// loudness pass, the encode, its meter, then the peaks, whose
// peaks.json gives the clamped duration too.
func TestRunSuccessWritesResultLast(t *testing.T) {
	for _, c := range []struct {
		preset, scenario string
		passes           []string
		source           media.SourceFacts
		dims             map[string][2]int
	}{
		{media.PresetVideo720p, "ok-video", []string{"probe", "video.mp4", "poster.jpg", "version"},
			media.SourceFacts{DurationMS: 9000, Width: 160, Height: 90, VideoCodec: "h264", AudioCodec: "aac"},
			map[string][2]int{"video.mp4": {160, 90}, "poster.jpg": {160, 90}}},
		{media.PresetAudioAAC, "ok-audio", []string{"probe", "meter source", "audio.mp4", "meter audio.mp4", peaksRaw, "version"},
			media.SourceFacts{DurationMS: 9000, AudioCodec: "aac"}, nil},
	} {
		t.Run(c.preset, func(t *testing.T) {
			h, p, cfg, record := runJobSetup(t, c.preset, c.scenario)
			if code := runFor(t, cfg, p); code != media.ExitDone {
				t.Fatalf("Run = %d, want 0; logs %q", code, h.Logs())
			}
			h.s.CheckClean(t)
			names := media.OutputNames(c.preset)
			want := []string{"GET " + srcPath}
			for _, n := range names {
				want = append(want, "PUT "+outPrefix+n)
			}
			want = append(want, "PUT "+resultPath)
			if got := requestLines(h.s.Requests()); !slices.Equal(got, want) {
				t.Fatalf("requests\n got %q\nwant %q", got, want)
			}
			if got := passKinds(fakeRuns(t, record)); !slices.Equal(got, c.passes) {
				t.Fatalf("passes %q, want %q", got, c.passes)
			}
			b, _ := h.s.Object(resultPath)
			r, err := media.ParseResult(b, testExec, c.preset)
			if err != nil {
				t.Fatalf("ParseResult: %v\n%s", err, b)
			}
			if r.Error != "" || r.Source == nil || *r.Source != c.source || r.FFmpeg != fakeVersion {
				t.Fatalf("result %s", b)
			}
			for i, o := range r.Outputs {
				held, _ := h.s.Object(outPrefix + o.Name)
				h.s.mu.Lock()
				etag := h.s.objects[outPrefix+o.Name].etag
				h.s.mu.Unlock()
				d := c.dims[o.Name]
				if o.Name != names[i] || o.Bytes != int64(len(held)) || o.ETag != etag || o.ContentType != media.ContentType(o.Name) || o.Width != d[0] || o.Height != d[1] {
					t.Errorf("output %d: %+v; the store holds %d bytes, ETag %q", i, o, len(held), etag)
				}
			}
			media0, _ := fmp4Files.ReadFile("testdata/fmp4/" + names[0])
			if got, _ := h.s.Object(outPrefix + names[0]); !bytes.Equal(got, media0) {
				t.Error("the media file uploaded is not the encode's")
			}
			if pl, _ := h.s.Object(outPrefix + names[1]); !bytes.HasPrefix(pl, []byte("#EXTM3U\n")) || !bytes.Contains(pl, []byte("\n"+names[0]+"\n")) {
				t.Errorf("playlist %q", pl)
			}
			if c.preset == media.PresetAudioAAC {
				pk, _ := h.s.Object(outPrefix + "peaks.json")
				var v struct {
					Version    int     `json:"version"`
					DurationMS int64   `json:"duration_ms"`
					Peaks      []uint8 `json:"peaks"`
				}
				if err := json.Unmarshal(pk, &v); err != nil || v.Version != 1 || v.DurationMS != 9000 || len(v.Peaks) != peakCount {
					t.Errorf("peaks.json: version %d, %d ms, %d peaks, %v", v.Version, v.DurationMS, len(v.Peaks), err)
				}
			}
			for _, line := range h.Logs() {
				for _, s := range h.s.secrets() {
					if strings.Contains(line, s) {
						t.Errorf("log %q contains %q", line, s)
					}
				}
			}
		})
	}
}

// TestRunNamedErrorWritesResultAndExits1: an M4A with cover art under
// video-720p is no_video (preflight F17). Nothing is encoded, no output
// is PUT, and the result names the code with what the probe read (branch
// review round 1, P2-3); Run exits 1.
func TestRunNamedErrorWritesResultAndExits1(t *testing.T) {
	h, p, cfg, record := runJobSetup(t, media.PresetVideo720p, "probe-m4a-cover-art")
	if code := runFor(t, cfg, p); code != media.ExitFailed {
		t.Fatalf("Run = %d, want 1", code)
	}
	want := []string{"GET " + srcPath, "PUT " + resultPath}
	if got := requestLines(h.s.Requests()); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	b, _ := h.s.Object(resultPath)
	r, err := media.ParseResult(b, testExec, media.PresetVideo720p)
	probed := media.SourceFacts{DurationMS: 3000, AudioCodec: "aac"}
	if err != nil || r.Error != media.CodeNoVideo || r.Source == nil || *r.Source != probed || len(r.Outputs) != 0 {
		t.Fatalf("result %s, %v", b, err)
	}
	if got := passKinds(fakeRuns(t, record)); !slices.Equal(got, []string{"probe"}) {
		t.Fatalf("passes %q, want the probe alone", got)
	}
	h.s.CheckClean(t)
}

// TestRunExpiryBeforeLastUploadExits75: the clock reaches the grant's
// expiry once the second output is stored: the third PUT never begins,
// no result is written, and Run exits 75.
func TestRunExpiryBeforeLastUploadExits75(t *testing.T) {
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
	cfg.Now = func() time.Time {
		if len(puts(h.s.Requests())) >= 2 {
			return h.s.expiry
		}
		return h.clock.Now()
	}
	if code := runFor(t, cfg, p); code != media.ExitGrantExpired {
		t.Fatalf("Run = %d, want 75", code)
	}
	want := []string{"GET " + srcPath, "PUT " + outPrefix + "video.mp4", "PUT " + outPrefix + "video.m3u8"}
	if got := requestLines(h.s.Requests()); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	if _, ok := h.s.Object(resultPath); ok {
		t.Fatal("a result was written")
	}
}

// waitForPID waits for the fake to write its pid to path.
func waitForPID(t *testing.T, path string, done <-chan int) int {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	limit := time.NewTimer(20 * time.Second)
	defer limit.Stop()
	for {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			pid, err := strconv.Atoi(string(b))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		select {
		case <-tick.C:
		case code := <-done:
			t.Fatalf("Run ended (%d) before the encode began", code)
		case <-limit.C:
			t.Fatal("the encode never began")
		}
	}
}

// wantGone fails t if pid still exists (runChild reaped it, so a
// zombie would not do either).
func wantGone(t *testing.T, pid int) {
	t.Helper()
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("the encode (pid %d) is still there: %v", pid, err)
	}
}

// hangSetup is runJobSetup on ok-video-hang, with its pid file.
func hangSetup(t *testing.T) (*harness, media.Payload, Config, string) {
	t.Helper()
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video-hang")
	pidFile := filepath.Join(t.TempDir(), "pid")
	cfg.extraEnv = append(append([]string(nil), cfg.extraEnv...), fakePIDFileEnv+"="+pidFile)
	return h, p, cfg, pidFile
}

// TestRunSIGTERMKillsChildren: SIGTERM to the process while an encode
// that ignores SIGTERM runs: Run kills it (and reaps it), writes nothing
// more, and exits 143.
func TestRunSIGTERMKillsChildren(t *testing.T) {
	// The test's own handler keeps the test process alive whatever Run
	// has registered.
	safety := make(chan os.Signal, 1)
	signal.Notify(safety, syscall.SIGTERM)
	defer signal.Stop(safety)

	h, p, cfg, pidFile := hangSetup(t)
	done := make(chan int, 1)
	go func() { done <- runFor(t, cfg, p) }()
	pid := waitForPID(t, pidFile, done)
	if err := unix.Kill(os.Getpid(), unix.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != exitStopped {
			t.Fatalf("Run = %d, want %d", code, exitStopped)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not end on SIGTERM")
	}
	wantGone(t, pid)
	if got := requestLines(h.s.Requests()); !slices.Equal(got, []string{"GET " + srcPath}) {
		t.Fatalf("requests %q, want the source's GET alone", got)
	}
}

// TestRunGrantDeadlineEndsFFmpeg: an encode still running at the grant's
// expiry is killed then (every pass runs under the grant's deadline),
// nothing is uploaded, no result is written, and Run exits 75.
func TestRunGrantDeadlineEndsFFmpeg(t *testing.T) {
	h, p, cfg, pidFile := hangSetup(t)
	// 5 s of grant left: room for the download and the probe to finish
	// first, even under -race; the encode then hangs past it.
	h.clock.Set(h.s.expiry.Add(-5 * time.Second))
	done := make(chan int, 1)
	go func() { done <- runFor(t, cfg, p) }()
	pid := waitForPID(t, pidFile, done)
	select {
	case code := <-done:
		if code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want 75", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the encode outlived the grant")
	}
	wantGone(t, pid)
	if got := requestLines(h.s.Requests()); !slices.Equal(got, []string{"GET " + srcPath}) {
		t.Fatalf("requests %q, want the source's GET alone", got)
	}
}

// TestRunPosterMissingIsUnreadable: a poster run that exits 0 and
// writes nothing (no frame, from 1 s in and again from the first frame)
// is unreadable: the result names it and no output is PUT.
func TestRunPosterMissingIsUnreadable(t *testing.T) {
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video-noposter")
	if code := runFor(t, cfg, p); code != media.ExitFailed {
		t.Fatalf("Run = %d, want 1", code)
	}
	wantOnlyResult(t, h, media.PresetVideo720p, media.CodeUnreadable)
}

// TestRunRefusedOutputUploadsNothing: a poster left as a symlink out of
// the scratch is refused by collect: engine_failed, and none of the
// three outputs is PUT.
func TestRunRefusedOutputUploadsNothing(t *testing.T) {
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video-poster-link")
	if code := runFor(t, cfg, p); code != media.ExitFailed {
		t.Fatalf("Run = %d, want 1", code)
	}
	wantOnlyResult(t, h, media.PresetVideo720p, media.CodeEngineFailed)
}

// wantOnlyResult fails t unless the store saw the source's GET and a
// result naming code, and nothing else.
func wantOnlyResult(t *testing.T, h *harness, preset, code string) {
	t.Helper()
	want := []string{"GET " + srcPath, "PUT " + resultPath}
	if got := requestLines(h.s.Requests()); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	b, _ := h.s.Object(resultPath)
	if r, err := media.ParseResult(b, testExec, preset); err != nil || r.Error != code {
		t.Fatalf("result %s, %v; want %s", b, err, code)
	}
}

// TestRunResultRefusedIsNotRetried: when the store refuses the success
// result (a 400), the job exits 1 with that one attempt: no error
// result is written after it.
func TestRunResultRefusedIsNotRetried(t *testing.T) {
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
	h.s.OnPut = func(n int) int {
		if n == 4 {
			return http.StatusBadRequest
		}
		return 0
	}
	if code := runFor(t, cfg, p); code != media.ExitFailed {
		t.Fatalf("Run = %d, want 1", code)
	}
	if got := puts(h.s.Requests()); len(got) != 4 || got[3].Path != resultPath {
		t.Fatalf("PUTs %q, want three outputs and one result", requestLines(got))
	}
	if !slices.Contains(h.Logs(), "codec: converted, but the result could not be written") {
		t.Fatalf("logs %q", h.Logs())
	}
}

// TestRunFailureResultMeetsTheExpiry (Astra P2): a named error whose
// failure result cannot begin because the grant's expiry has come,
// before its PUT or during its retry wait, exits 75 (grant_expired),
// not 1, and no result is stored.
func TestRunFailureResultMeetsTheExpiry(t *testing.T) {
	t.Run("before its PUT", func(t *testing.T) {
		h, p, cfg, record := runJobSetup(t, media.PresetVideo720p, "probe-m4a-cover-art")
		cfg.Now = func() time.Time {
			if _, err := os.Stat(record); err == nil {
				return h.s.expiry // once the probe has run
			}
			return h.clock.Now()
		}
		if code := runFor(t, cfg, p); code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want 75", code)
		}
		if got := requestLines(h.s.Requests()); !slices.Equal(got, []string{"GET " + srcPath}) {
			t.Fatalf("requests %q, want the source's GET alone", got)
		}
	})
	t.Run("during its retry wait", func(t *testing.T) {
		h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "probe-m4a-cover-art")
		h.s.OnPut = firstPut(dropConnection)
		h.onWait = func() { h.clock.Set(h.s.expiry) }
		if code := runFor(t, cfg, p); code != media.ExitGrantExpired {
			t.Fatalf("Run = %d, want 75", code)
		}
		if got := requestLines(h.s.Requests()); !slices.Equal(got, []string{"GET " + srcPath, "PUT " + resultPath}) {
			t.Fatalf("requests %q, want the GET and one broken result PUT", got)
		}
		if _, ok := h.s.Object(resultPath); ok {
			t.Fatal("a result was stored")
		}
	})
}

// TestRunDeniedWritesTheFailureResult (Astra P2, Fable): a 403 well
// before the expiry, on an output or on the success result, is
// engine_failed, and the failure result is then written; Run exits 1.
func TestRunDeniedWritesTheFailureResult(t *testing.T) {
	for _, c := range []struct {
		name string
		at   int
		want []string
	}{
		{"an output", 1, []string{"GET " + srcPath, "PUT " + outPrefix + "video.mp4", "PUT " + resultPath}},
		{"the success result", 4, []string{"GET " + srcPath, "PUT " + outPrefix + "video.mp4", "PUT " + outPrefix + "video.m3u8",
			"PUT " + outPrefix + "poster.jpg", "PUT " + resultPath, "PUT " + resultPath}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
			h.s.OnPut = func(n int) int {
				if n == c.at {
					return http.StatusForbidden
				}
				return 0
			}
			if code := runFor(t, cfg, p); code != media.ExitFailed {
				t.Fatalf("Run = %d, want 1", code)
			}
			if got := requestLines(h.s.Requests()); !slices.Equal(got, c.want) {
				t.Fatalf("requests\n got %q\nwant %q", got, c.want)
			}
			b, _ := h.s.Object(resultPath)
			if r, err := media.ParseResult(b, testExec, media.PresetVideo720p); err != nil || r.Error != media.CodeEngineFailed {
				t.Fatalf("result %s, %v", b, err)
			}
			if !slices.Contains(h.Logs(), "codec: the store refused "+map[int]string{1: "video.mp4", 4: "the result"}[c.at]+" (403) before the grant's expiry") {
				t.Fatalf("logs %q", h.Logs())
			}
		})
	}
}

// TestRunScratchFullIsEngineFailed: an encode that fails while the
// scratch's file system is full is the engine's failure (its storage
// was sized too small), not the source's: engine_failed; the same
// failure with room left is unreadable.
func TestRunScratchFullIsEngineFailed(t *testing.T) {
	for _, full := range []bool{true, false} {
		cfg, _ := fakeConfig(t, "fail")
		var lines []string
		cfg.Logf = func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
		cfg.diskFull = func(dir string) bool {
			if dir != cfg.Scratch {
				t.Errorf("diskFull asked of %s, not the scratch", dir)
			}
			return full
		}
		err := encode(context.Background(), cfg, "video", []string{"-i", "x", outPath(cfg, "video.mp4")})
		want := map[bool]string{true: media.CodeEngineFailed, false: media.CodeUnreadable}[full]
		if codeOf(err) != want {
			t.Fatalf("full %t: encode = %s, want %s", full, codeOf(err), want)
		}
		if full && (len(lines) != 1 || lines[0] != "codec: ffmpeg (video) failed with the scratch disk full") {
			t.Fatalf("logged %q", lines)
		}
	}
}

// TestRunScratchUnusableWritesEngineFailed: a scratch whose in/ is a
// link is refused before the source is fetched, and the result says
// engine_failed.
func TestRunScratchUnusableWritesEngineFailed(t *testing.T) {
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
	if err := os.Symlink(t.TempDir(), filepath.Join(cfg.Scratch, "in")); err != nil {
		t.Fatal(err)
	}
	if code := runFor(t, cfg, p); code != media.ExitFailed {
		t.Fatalf("Run = %d, want 1", code)
	}
	if got := requestLines(h.s.Requests()); !slices.Equal(got, []string{"PUT " + resultPath}) {
		t.Fatalf("requests %q, want the result alone", got)
	}
	b, _ := h.s.Object(resultPath)
	if r, err := media.ParseResult(b, testExec, media.PresetVideo720p); err != nil || r.Error != media.CodeEngineFailed {
		t.Fatalf("result %s, %v", b, err)
	}
}

// TestRealRun: Run end to end on the real ffmpeg (skipped without it,
// realConfig): a 1080p clip with audio and a 10 s stereo WAV, each
// converted, uploaded and reported, with the real version and sizes.
func TestRealRun(t *testing.T) {
	for _, c := range []struct {
		recipe, preset string
		durationMS     int64
		w, h           int
	}{
		{"h264-1080p", media.PresetVideo720p, 2500, 1280, 720},
		{"fixture-audio", media.PresetAudioAAC, 10000, 0, 0},
	} {
		t.Run(c.recipe, func(t *testing.T) {
			real := realConfig(t)
			makeSource(t, real, c.recipe)
			data, err := os.ReadFile(sourcePath(real))
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t)
			p := h.s.payload(t, c.preset, data, 64*mib)
			cfg := h.cfg
			cfg.Scratch = t.TempDir()
			cfg.FFmpeg, cfg.FFprobe, cfg.extraEnv = real.FFmpeg, real.FFprobe, real.extraEnv
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if code := Run(ctx, cfg, marshal(t, p)); code != media.ExitDone {
				t.Fatalf("Run = %d; logs %q", code, h.Logs())
			}
			b, _ := h.s.Object(resultPath)
			r, err := media.ParseResult(b, testExec, c.preset)
			if err != nil {
				t.Fatalf("ParseResult: %v", err)
			}
			t.Logf("result %s; log %q", b, h.Logs())
			if d := r.Source.DurationMS - c.durationMS; d < -100 || d > 100 || !strings.HasPrefix(r.FFmpeg, "7.") {
				t.Fatalf("result %s", b)
			}
			for _, o := range r.Outputs {
				if (o.Name == "video.mp4" || o.Name == "poster.jpg") && (o.Width != c.w || o.Height != c.h) {
					t.Errorf("%s is %dx%d, want %dx%d", o.Name, o.Width, o.Height, c.w, c.h)
				}
			}
			if c.preset == media.PresetVideo720p {
				if poster, _ := h.s.Object(outPrefix + "poster.jpg"); !bytes.HasPrefix(poster, []byte{0xff, 0xd8}) {
					t.Error("the poster is not a JPEG")
				}
			}
			h.s.CheckClean(t)
		})
	}
}
