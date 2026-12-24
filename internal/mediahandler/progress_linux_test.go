//go:build linux

package mediahandler

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

const progressPath = "/results/media-results/" + testExec + ".progress.json"

func init() {
	// ok-video-half reports half of the 9 s grant, then waits to be let
	// go through the fifo in fakePIDFileEnv before it writes its video.
	fakeScenarios["ok-video-half"] = func(args []string) int {
		return fakeOK("ok-av", args, func(name string) (int, bool) {
			if name != "video.mp4" {
				return 0, false
			}
			fmt.Print("out_time_us=N/A\nprogress=continue\nout_time_us=4500000\nprogress=continue\n")
			if _, err := os.ReadFile(os.Getenv(fakePIDFileEnv)); err != nil {
				return 1, true
			}
			return 0, false
		})
	}
}

// progressSetup is runJobSetup on ok-video-half with a progress transfer.
// letGo ends the encode's wait; so does the reporter's own wait, which
// follows its first PUT's answer.
func progressSetup(t *testing.T) (h *harness, p media.Payload, cfg Config, letGo func(), record string) {
	t.Helper()
	h, p, cfg, record = runJobSetup(t, media.PresetVideo720p, "ok-video-half")
	fifo := filepath.Join(t.TempDir(), "go")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.extraEnv = append(cfg.extraEnv, fakePIDFileEnv+"="+fifo)
	cfg.Progress = h.s.progress(t)
	var once sync.Once
	letGo = func() { once.Do(func() { _ = os.WriteFile(fifo, nil, 0) }) }
	wait := cfg.wait
	cfg.wait = func(ctx context.Context, d time.Duration) error {
		if d == progressEvery {
			letGo()
		}
		return wait(ctx, d)
	}
	return h, p, cfg, letGo, record
}

// TestRunReportsProgress: the encode's percentage is at the progress key
// while it runs, through the presigned transfer, and the job then ends as
// any other does. Only the video's encode is asked to report.
func TestRunReportsProgress(t *testing.T) {
	h, p, cfg, _, record := progressSetup(t)
	if code := runFor(t, cfg, p); code != media.ExitDone {
		t.Fatalf("Run = %d; logs %q", code, h.Logs())
	}
	h.s.CheckClean(t)
	if got, _ := h.s.Object(progressPath); string(got) != `{"percent":50}` {
		t.Fatalf("progress object %q", got)
	}
	want := []string{"GET " + srcPath, "PUT " + progressPath}
	for _, n := range media.OutputNames(p.Preset) {
		want = append(want, "PUT "+outPrefix+n)
	}
	if got := requestLines(h.s.Requests()); !slices.Equal(got, append(want, "PUT "+resultPath)) {
		t.Fatalf("requests %q", got)
	}
	for _, r := range fakeRuns(t, record) {
		video := filepath.Base(r.Args[len(r.Args)-1]) == "video.mp4"
		if slices.Contains(r.Args, "-progress") != video {
			t.Errorf("arguments %q", r.Args)
		}
	}
}

// TestProgressNeverFailsTheJob: a store that refuses the progress PUT, or
// takes it and never answers, changes nothing about the job, and nothing
// about the transfer is logged.
func TestProgressNeverFailsTheJob(t *testing.T) {
	for name, answer := range map[string]int{"refused": http.StatusForbidden, "dropped": dropConnection, "held": holdPut} {
		t.Run(name, func(t *testing.T) {
			h, p, cfg, letGo, _ := progressSetup(t)
			h.s.OnPut = func(n int) int {
				if n > 1 {
					return 0
				}
				if answer == holdPut {
					go letGo() // the reporter is never answered
				}
				return answer
			}
			if code := runFor(t, cfg, p); code != media.ExitDone {
				t.Fatalf("Run = %d; logs %q", code, h.Logs())
			}
			logs := strings.Join(h.Logs(), "\n")
			for _, s := range h.s.secrets() {
				if strings.Contains(logs, s) {
					t.Errorf("the log carries %q", s)
				}
			}
		})
	}
}

// TestReportProgressGivesUp: after progressFailures refusals in a row the
// reporter sends nothing more, and stop returns.
func TestReportProgressGivesUp(t *testing.T) {
	h, p, cfg, _, _ := progressSetup(t)
	h.s.OnPut = func(int) int { return http.StatusForbidden }
	waits := make(chan struct{})
	cfg.wait = func(ctx context.Context, d time.Duration) error {
		if d != progressEvery {
			t.Errorf("waited %s", d)
		}
		waits <- struct{}{}
		return ctx.Err()
	}
	percent := make(chan int)
	stop := reportProgress(context.Background(), cfg, p, percent)
	for n := range progressFailures {
		percent <- n + 1
		<-waits
	}
	select {
	case percent <- progressFailures + 1:
		t.Error("still taking percentages")
	case <-time.After(100 * time.Millisecond):
	}
	stop()
	if n := len(h.s.Requests()); n != progressFailures {
		t.Fatalf("%d requests, want %d", n, progressFailures)
	}
}
