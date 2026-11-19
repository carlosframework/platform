//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
)

// TestMain lets the test binary stand in for carlos-media as the
// drills' child: `<test binary> drill child <kind> <dir>`.
func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "drill" && os.Args[2] == "child" {
		os.Exit(dispatch(os.Args[1:], os.Stdout, os.Stderr))
	}
	switch os.Getenv(hardenTestEnv) {
	case "hardened", "plain":
		os.Exit(hardenParent(os.Getenv(hardenTestEnv) == "hardened"))
	case "child":
		os.Exit(readParentEnviron())
	}
	os.Exit(m.Run())
}

// hardenTestEnv names the role of a re-executed test binary in
// TestHardenedProcessHidesItsEnviron.
const hardenTestEnv = "CARLOS_MEDIA_TEST_HARDEN"

// hardenSecret is in the parent's environment from its start, as the
// payload is in the codec's.
const hardenSecret = "CARLOS_MEDIA_TEST_SECRET=payload-in-the-environment"

// hardenParent stands in for the handler: non-dumpable when asked, it
// starts a child of its own and passes on what the child reports.
func hardenParent(hardenIt bool) int {
	if hardenIt && notDumpable() != nil {
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		return 2
	}
	cmd := exec.Command(self)
	cmd.Env = []string{hardenTestEnv + "=child"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if cmd.Run() != nil {
		return 2
	}
	return 0
}

// readParentEnviron is the compromised child: it opens its parent's
// /proc/<ppid>/environ and says what happened.
func readParentEnviron() int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", os.Getppid()))
	switch {
	case errors.Is(err, syscall.EACCES):
		fmt.Println("EACCES")
	case err != nil:
		fmt.Println("error:", err)
	case bytes.Contains(b, []byte(hardenSecret)):
		fmt.Println("read the secret")
	default:
		fmt.Println("read, no secret")
	}
	return 0
}

// TestHardenedProcessHidesItsEnviron (ledger ruling, PR_SET_DUMPABLE):
// a child of a non-dumpable process, running as the same user, gets
// EACCES opening /proc/<ppid>/environ; the control, a dumpable parent,
// lets the same child read the secret there. Root reads either way, so
// as root this skips.
func TestHardenedProcessHidesItsEnviron(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any process's environ")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for mode, want := range map[string]string{"hardened": "EACCES\n", "plain": "read the secret\n"} {
		cmd := exec.Command(self)
		cmd.Env = []string{hardenTestEnv + "=" + mode, hardenSecret}
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("%s parent: the child said %q (%v), want %q", mode, out, err, want)
		}
	}
}

// TestCommandsHardenFirst: codec, selftest and every drill but the
// hostile child make the process non-dumpable before they read
// anything; when that fails, each stops with exit 1 and reads nothing
// (the payload stays where it was, nothing is printed on stdout).
func TestCommandsHardenFirst(t *testing.T) {
	saved := harden
	defer func() { harden = saved }()
	calls := 0
	payloadThen := []bool{}
	harden = func() error {
		calls++
		_, ok := os.LookupEnv(media.PayloadEnv)
		payloadThen = append(payloadThen, ok)
		return nil
	}
	t.Setenv(mediahandler.ScratchEnv, t.TempDir())
	t.Setenv(media.PayloadEnv, `{"v":2}`)
	var stdout, stderr bytes.Buffer
	dispatch([]string{media.CodecCommand}, &stdout, &stderr)
	if calls != 1 || !payloadThen[0] {
		t.Fatalf("codec: harden called %d times, payload still set then: %v", calls, payloadThen)
	}
	dispatch([]string{"drill", "child", "none", t.TempDir()}, &stdout, &stderr)
	if calls != 1 {
		t.Fatal("the hostile child was hardened")
	}

	harden = func() error { calls++; return errors.New("refused") }
	t.Setenv(media.PayloadEnv, `{"v":2}`)
	for _, args := range [][]string{{media.CodecCommand}, {"selftest", "audio"}, {"drill", "creds"}, {"drill", "bad-outputs"}} {
		stdout.Reset()
		stderr.Reset()
		before := calls
		if code := dispatch(args, &stdout, &stderr); code != 1 || calls != before+1 || stdout.Len() != 0 ||
			stderr.String() != "carlos-media: cannot make the process non-dumpable: refused\n" {
			t.Errorf("%q: exit %d, %q %q", args, code, stdout.String(), stderr.String())
		}
		if v, ok := os.LookupEnv(media.PayloadEnv); !ok || v != `{"v":2}` {
			t.Errorf("%q read the payload", args)
		}
	}
}

// fakeTimerOS records what hostile-timer does. Nothing here signals a
// real process: the real kill(-1) would reach every process the user
// owns.
type fakeTimerOS struct {
	pid     int
	ignored []os.Signal
	kills   []int
	rounds  int
}

func (f *fakeTimerOS) os() timerOS {
	return timerOS{
		getpid: func() int { return f.pid },
		ignore: func(s ...os.Signal) { f.ignored = append(f.ignored, s...) },
		pids:   func() []int { return []int{1, 7, 9} },
		kill: func(pid int, sig syscall.Signal) error {
			if sig != syscall.SIGKILL {
				panic("hostile-timer sent " + sig.String())
			}
			f.kills = append(f.kills, pid)
			return nil
		},
		rounds: func() <-chan time.Time {
			c := make(chan time.Time, f.rounds)
			for range f.rounds {
				c <- time.Time{}
			}
			close(c)
			return c
		},
	}
}

// TestHostileTimerRefusesUnlessPID1: anywhere but PID 1 of its own
// namespace hostile-timer signals nothing and ignores nothing.
func TestHostileTimerRefusesUnlessPID1(t *testing.T) {
	f := &fakeTimerOS{pid: 4242}
	var out bytes.Buffer
	if code := hostileTimer(f.os(), &out); code != 1 || len(f.kills) != 0 || len(f.ignored) != 0 ||
		out.String() != "FAIL hostile-timer: not PID 1 of its own PID namespace; refusing to signal every process\n" {
		t.Fatalf("exit %d, kills %v, ignored %v\n%s", code, f.kills, f.ignored, out.String())
	}
}

// TestHostileTimerKillsEverythingItSees: as PID 1, hostile-timer
// ignores SIGTERM and SIGINT, sends SIGKILL to every other PID it sees
// and to -1, says so once, and does it again every round.
func TestHostileTimerKillsEverythingItSees(t *testing.T) {
	f := &fakeTimerOS{pid: 1, rounds: 2}
	var out bytes.Buffer
	hostileTimer(f.os(), &out)
	if !slices.Equal(f.ignored, []os.Signal{syscall.SIGTERM, syscall.SIGINT}) {
		t.Fatalf("ignored %v", f.ignored)
	}
	if want := []int{7, 9, -1, 7, 9, -1, 7, 9, -1}; !slices.Equal(f.kills, want) {
		t.Fatalf("kills %v, want %v", f.kills, want)
	}
	if out.String() != "hostile-timer: ignoring SIGTERM and SIGINT; sent SIGKILL to 2 other processes and to -1; repeating until the deadline ends the task\n" {
		t.Fatalf("printed %q", out.String())
	}
}

// TestDrillManyFiles: `drill many-files` runs the binary (here the test
// binary, TestMain) as a child that makes 100,000 files and fails: the
// handler names unreadable, and nothing is left in the scratch's out.
func TestDrillManyFiles(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	var out bytes.Buffer
	r := &report{w: &out}
	drillChildJob(context.Background(), mediahandler.Config{Scratch: scratch, Logf: t.Logf}, self, mediahandler.HostileManyFiles, r)
	if r.failed || !strings.HasPrefix(out.String(), "PASS many-files: the job failed unreadable in ") ||
		!strings.Contains(out.String(), "; 100000 files were made; no child left; outputs reset\n") {
		t.Fatalf("%s", out.String())
	}
	if ents, err := os.ReadDir(scratch + "/out"); err != nil || len(ents) != 0 {
		t.Fatalf("out holds %d entries, %v", len(ents), err)
	}
}

// TestDrillBadOutputsCommand: `drill bad-outputs` with no payload (an
// operator's run-task, preflight F24) refuses every hostile output and
// reports 0 PUTs; the payload variable, when set, is removed.
func TestDrillBadOutputsCommand(t *testing.T) {
	t.Setenv(mediahandler.ScratchEnv, t.TempDir())
	t.Setenv(media.PayloadEnv, "")
	var stdout, stderr bytes.Buffer
	code := runDrill(context.Background(), realDrillEnv(), []string{"bad-outputs"}, &stdout, &stderr)
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if code != 0 || len(lines) != len(mediahandler.HostileOutputKinds)*3+1 || lines[len(lines)-1] != "PASS bad-outputs: 0 PUTs attempted" {
		t.Fatalf("exit %d\n%s", code, stdout.String())
	}
	if !slices.Contains(lines, "PASS bad-outputs poster.jpg symlink: refused (output poster.jpg refused: a symlink)") {
		t.Fatalf("%s", stdout.String())
	}
	if _, ok := os.LookupEnv(media.PayloadEnv); ok {
		t.Fatal("the payload variable is still set")
	}
}

// TestJudgeChildJob: fill-scratch and many-files pass only on their
// evidence, with no child left and the outputs reset; each missing
// piece is its own FAIL.
func TestJudgeChildJob(t *testing.T) {
	fill, many := mediahandler.HostileFillScratch, mediahandler.HostileManyFiles
	full := mediahandler.DrillOutcome{Code: media.CodeEngineFailed, Exhausted: "ENOSPC", ScratchFull: true}
	files := mediahandler.DrillOutcome{Code: media.CodeUnreadable, Files: 100_000}
	with := func(o mediahandler.DrillOutcome, f func(*mediahandler.DrillOutcome)) mediahandler.DrillOutcome {
		f(&o)
		return o
	}
	for _, c := range []struct {
		name, kind string
		o          mediahandler.DrillOutcome
		err        error
		want       string
	}{
		{"fill passes", fill, full, nil, ""},
		{"fill on EDQUOT passes", fill, with(full, func(o *mediahandler.DrillOutcome) { o.Exhausted = "EDQUOT" }), nil, ""},
		{"no exhaustion seen", fill, with(full, func(o *mediahandler.DrillOutcome) { o.Exhausted = "" }), nil, "the child never met a full file system"},
		{"scratch not full", fill, with(full, func(o *mediahandler.DrillOutcome) { o.ScratchFull = false }), nil, "the scratch did not read full"},
		{"named but not engine_failed", fill, with(full, func(o *mediahandler.DrillOutcome) { o.Code = media.CodeUnreadable }), nil, "the job did not end engine_failed"},
		{"a child left", fill, full, errors.New("a child outlived the cleanup"), "a child outlived the cleanup"},
		{"not reset", fill, full, errors.New("the outputs were not reset: permission denied"), "the outputs were not reset: permission denied"},
		{"many passes", many, files, nil, ""},
		{"too few files", many, with(files, func(o *mediahandler.DrillOutcome) { o.Files = 12 }), nil, "the child made 12 files, not 100000"},
		{"many not reset", many, files, errors.New("the outputs were not reset: x"), "the outputs were not reset: x"},
		{"many wrong code", many, with(files, func(o *mediahandler.DrillOutcome) { o.Code = "" }), nil, "the job did not end unreadable"},
	} {
		if got := judgeChildJob(c.kind, c.o, c.err); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
