//go:build linux

package mediahandler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

func init() {
	// die-<signal> kills itself with that signal.
	for name, sig := range map[string]syscall.Signal{"die-sigkill": syscall.SIGKILL, "die-sigsegv": syscall.SIGSEGV, "die-sigabrt": syscall.SIGABRT} {
		fakeScenarios[name] = func([]string) int {
			_ = syscall.Kill(os.Getpid(), sig)
			return blockForever() // until the signal lands
		}
	}
	// encode writes a byte to its last argument (the output), as an
	// encode that succeeds does; a poster sought anywhere but 0 finds no
	// frame: it exits 1 having written a partial file, as Debian's
	// ffmpeg 7.1.5 does past the video's end (encode-empty: exits 0
	// having written nothing, as another build might).
	fakeScenarios["encode"] = func(args []string) int {
		if slices.Contains(args, "-frames:v") && argAfter(args, "-ss") != "0.000" {
			_ = os.WriteFile(args[len(args)-1], nil, 0o600)
			fmt.Fprintln(os.Stderr, "fake: Could not open encoder before EOF")
			return 1
		}
		return fakeWriteOutput(args)
	}
	fakeScenarios["encode-empty"] = func(args []string) int {
		if slices.Contains(args, "-frames:v") && argAfter(args, "-ss") != "0.000" {
			return 0
		}
		return fakeWriteOutput(args)
	}
	// encode-poster-fails fails every poster.
	fakeScenarios["encode-poster-fails"] = func(args []string) int {
		if slices.Contains(args, "-frames:v") {
			fmt.Fprintln(os.Stderr, "fake: Invalid data found when processing input")
			return 1
		}
		return fakeWriteOutput(args)
	}
	// encode-poster-killed is killed by SIGKILL on the poster.
	fakeScenarios["encode-poster-killed"] = func(args []string) int {
		if slices.Contains(args, "-frames:v") {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			return blockForever()
		}
		return fakeWriteOutput(args)
	}
}

// fakeWriteOutput writes one byte to the last argument, the output,
// which must not exist: ffmpeg without -y, its stdin closed, refuses
// to overwrite.
func fakeWriteOutput(args []string) int {
	f, err := os.OpenFile(args[len(args)-1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write([]byte{1})
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return 1
	}
	return 0
}

// TestEncodeOutcomes: a clean exit is nil; a failure or a crash by a
// signal is unreadable, its stderr tail logged; a SIGKILL (the OOM
// killer) is engine_failed; a stopping task is its context's error; a
// binary that will not start is engine_failed.
func TestEncodeOutcomes(t *testing.T) {
	for _, c := range []struct {
		scenario, want, log string
	}{
		{"env", "nil", ""},
		{"fail", media.CodeUnreadable, `ffmpeg (video) failed: "fake: Invalid data`},
		{"die-sigsegv", media.CodeUnreadable, "ffmpeg (video) failed"},
		{"die-sigabrt", media.CodeUnreadable, "ffmpeg (video) failed"},
		{"die-sigkill", media.CodeEngineFailed, "killed by SIGKILL"},
	} {
		cfg, _ := fakeConfig(t, c.scenario)
		var logs []string
		cfg.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
		err := encode(context.Background(), cfg, "video", []string{"-i", "x"})
		if got := codeOf(err); got != c.want {
			t.Errorf("%s: %s, want %s", c.scenario, got, c.want)
		}
		if c.log != "" && !strings.Contains(strings.Join(logs, "\n"), c.log) {
			t.Errorf("%s: logged %q, want %q", c.scenario, logs, c.log)
		}
	}
	// The probe still calls a death by SIGKILL unreadable: only the
	// encodes tell it apart.
	cfg, _ := fakeConfig(t, "die-sigkill")
	if _, err := probe(context.Background(), cfg, "mov", media.PresetVideo720p); codeOf(err) != media.CodeUnreadable {
		t.Errorf("probe killed by SIGKILL: %s, want unreadable", codeOf(err))
	}
	cfg, _ = fakeConfig(t, "block")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := encode(ctx, cfg, "video", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopping task: %v", err)
	}
	cfg.FFmpeg = "/nonexistent/ffmpeg"
	if err := encode(context.Background(), cfg, "video", nil); codeOf(err) != media.CodeEngineFailed {
		t.Errorf("no binary: %s", codeOf(err))
	}
}

// TestEncodeVideoRunsVideoThenPoster: the video encode, then the
// poster at 1 s; when that finds no frame (a header duration longer
// than the video: ffmpeg fails, or exits 0 having written nothing), the
// poster again from the first frame, over whatever the first run left.
// Each run is the builders' arguments. A failed video encode starts no
// poster; a poster at 0 or killed by SIGKILL is not run again.
func TestEncodeVideoRunsVideoThenPoster(t *testing.T) {
	f := goodVideo()
	f.DurationMS = 3000
	p := videoPayload(3000)
	first := f
	first.DurationMS = 0
	for _, scenario := range []string{"encode", "encode-empty"} {
		cfg, record := fakeConfig(t, scenario)
		if err := encodeVideo(context.Background(), cfg, p, "mov", f); err != nil {
			t.Fatalf("%s: %v", scenario, err)
		}
		runs := fakeRuns(t, record)
		want := [][]string{videoArgs(cfg, f, p, "mov"), posterArgs(cfg, f, p, "mov"), posterArgs(cfg, first, p, "mov")}
		if len(runs) != len(want) {
			t.Fatalf("%s: %d runs, want %d", scenario, len(runs), len(want))
		}
		for i, r := range runs {
			if !slices.Equal(r.Args, want[i]) {
				t.Errorf("%s: run %d:\n got %q\nwant %q", scenario, i, r.Args, want[i])
			}
		}
		for _, n := range []string{"video.mp4", "poster.jpg"} {
			if b, err := os.ReadFile(outPath(cfg, n)); err != nil || len(b) != 1 {
				t.Errorf("%s: %s: %d bytes, %v", scenario, n, len(b), err)
			}
		}
	}
	for _, c := range []struct {
		scenario   string
		durationMS int64
		want       string
		runs       int
	}{
		// A poster found on the first try.
		{"encode", 0, "nil", 2},
		// A poster at 0 that fails is not tried again; one at 1 s is,
		// once.
		{"encode-poster-fails", 0, media.CodeUnreadable, 2},
		{"encode-poster-fails", 3000, media.CodeUnreadable, 3},
		{"encode-poster-killed", 3000, media.CodeEngineFailed, 2},
		{"fail", 3000, media.CodeUnreadable, 1},
	} {
		cfg, record := fakeConfig(t, c.scenario)
		f.DurationMS = c.durationMS
		if err := encodeVideo(context.Background(), cfg, p, "mov", f); codeOf(err) != c.want {
			t.Errorf("%s at %d ms: %s, want %s", c.scenario, c.durationMS, codeOf(err), c.want)
		}
		if n := len(fakeRuns(t, record)); n != c.runs {
			t.Errorf("%s at %d ms: %d runs, want %d", c.scenario, c.durationMS, n, c.runs)
		}
	}
}

// TestEncodeAudioRunsAudioArgs: one run, audioArgs with the gain.
func TestEncodeAudioRunsAudioArgs(t *testing.T) {
	cfg, record := fakeConfig(t, "encode")
	f := probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "aac", Channels: 2, DurationMS: 5000}
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	if err := encodeAudio(context.Background(), cfg, p, "mov", f, -2.5); err != nil {
		t.Fatal(err)
	}
	runs := fakeRuns(t, record)
	if len(runs) != 1 || !slices.Equal(runs[0].Args, audioArgs(cfg, f, p, "mov", -2.5)) {
		t.Errorf("runs %+v", runs)
	}
}
