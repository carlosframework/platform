//go:build linux

package mediahandler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// fakeFIFOEnv names a FIFO the "fifo" fakes read to its end.
const fakeFIFOEnv = "MEDIA_FAKE_FIFO"

func init() {
	// escape: the child starts a grandchild in a new session, which
	// starts a leaf in another; both hold the child's stderr and catch
	// SIGTERM and SIGHUP. The child prints every pid and "ready", then
	// exits 0. escape-block: the same, but the child then blocks.
	fakeScenarios["escape"] = func([]string) int { return fakeEscape(false) }
	fakeScenarios["escape-block"] = func([]string) int { return fakeEscape(true) }
	fakeScenarios["escape-grandchild"] = fakeEscapeGrandchild
	// join-parent-group moves itself into its parent's process group
	// (out of the one runChild gave it), prints its pid and "ready",
	// and blocks.
	fakeScenarios["join-parent-group"] = func([]string) int {
		pgid, err := unix.Getpgid(os.Getppid())
		if err != nil || unix.Setpgid(0, pgid) != nil {
			return 1
		}
		fmt.Printf("pid %d\nready\n", os.Getpid())
		return blockForever()
	}
	// pid-block prints its pid and blocks.
	fakeScenarios["pid-block"] = func([]string) int {
		fmt.Printf("pid %d\n", os.Getpid())
		return blockForever()
	}
	// fifo prints "ready", reads fakeFIFOEnv's FIFO to its end and
	// exits 0.
	fakeScenarios["fifo"] = func([]string) int {
		fmt.Println("ready")
		f, err := os.Open(os.Getenv(fakeFIFOEnv))
		if err != nil {
			return 1
		}
		_, _ = io.Copy(io.Discard, f)
		return 0
	}
	// handler is the codec process itself: it runs pid-block under
	// runChild, its stdout passed through, and never returns.
	fakeScenarios["handler"] = func([]string) int {
		exe, err := os.Executable()
		if err != nil {
			return 1
		}
		cfg := Config{FFmpeg: exe, Scratch: os.TempDir(), Logf: func(string, ...any) {}, extraEnv: []string{fakeEnv + "=pid-block"}}
		_, _ = runChildTo(context.Background(), cfg, exe, nil, "", os.Stdout)
		return 1
	}
}

// startSelf starts the test binary as scenario in a new session.
func startSelf(scenario string, stdout io.Writer) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, fakeEnv+"=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, fakeEnv+"="+scenario)
	cmd.Stdout = stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, cmd.Start()
}

func fakeEscape(block bool) int {
	pr, pw, err := os.Pipe()
	if err != nil {
		return 1
	}
	gc, err := startSelf("escape-grandchild", pw)
	pw.Close()
	if err != nil {
		return 1
	}
	_ = gc.Process.Release()
	// The grandchild prints its lines and closes its stdout.
	lines, err := io.ReadAll(pr)
	if err != nil {
		return 1
	}
	fmt.Print(string(lines))
	fmt.Printf("child %d\nready\n", os.Getpid())
	if block {
		return blockForever()
	}
	return 0
}

func fakeEscapeGrandchild([]string) int {
	pr, pw, err := os.Pipe()
	if err != nil {
		return 1
	}
	leaf, err := startSelf("pid-block", pw)
	pw.Close()
	if err != nil {
		return 1
	}
	line, _ := bufio.NewReader(pr).ReadString('\n')
	fmt.Printf("leaf %s", strings.TrimPrefix(line, "pid "))
	fmt.Printf("grandchild %d\n", os.Getpid())
	_ = leaf.Process.Release()
	os.Stdout.Close()
	return blockForever()
}

// lineWriter collects a child's stdout and runs onLine for each line.
type lineWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	onLine func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		line := string(w.buf.Next(i + 1))
		if w.onLine != nil {
			w.onLine(strings.TrimSpace(line))
		}
	}
	return len(p), nil
}

// pids answers the "<role> <pid>" lines seen.
func pidsOf(lines []string) map[string]int {
	out := map[string]int{}
	for _, l := range lines {
		role, n, ok := strings.Cut(l, " ")
		if pid, err := strconv.Atoi(n); ok && err == nil {
			out[role] = pid
		}
	}
	return out
}

// alive reports whether pid is a process that has not exited (a
// zombie has exited).
func alive(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 || i+2 >= len(b) {
		return false
	}
	return b[i+2] != 'Z' && b[i+2] != 'X'
}

// exists reports whether pid is in the process table at all (zombies
// included): a process runChild reaped is not.
func exists(pid int) bool {
	return unix.Kill(pid, 0) == nil
}

// TestRunChildKillsEscapedDescendants: a child that forks a grandchild
// which calls setsid (and a leaf under that, in a session of its own),
// each holding the child's stderr and ignoring SIGTERM and SIGHUP:
// when runChild returns, none of the three exists, not even as a
// zombie. Once with the child exiting 0 by itself (runChild answers
// nil: the direct child is reaped by cmd.Wait, preflight F35), once
// with the context ending while the child blocks.
func TestRunChildKillsEscapedDescendants(t *testing.T) {
	for _, scenario := range []string{"escape", "escape-block"} {
		cfg, _ := fakeConfig(t, scenario)
		ctx, cancel := context.WithCancel(context.Background())
		var mu sync.Mutex
		var lines []string
		w := &lineWriter{onLine: func(l string) {
			mu.Lock()
			lines = append(lines, l)
			mu.Unlock()
			if l == "ready" && scenario == "escape-block" {
				cancel()
			}
		}}
		start := time.Now()
		_, err := runChildTo(ctx, cfg, cfg.FFmpeg, nil, filepath.Join(cfg.Scratch, "tmp"), w)
		cancel()
		took := time.Since(start)
		mu.Lock()
		pids := pidsOf(lines)
		mu.Unlock()
		switch scenario {
		case "escape":
			if err != nil {
				t.Errorf("%s: runChild = %v, want nil", scenario, err)
			}
		case "escape-block":
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: runChild = %v, want context.Canceled", scenario, err)
			}
		}
		if len(pids) != 3 {
			t.Fatalf("%s: the fake printed %q, want three pids", scenario, lines)
		}
		for role, pid := range pids {
			if exists(pid) {
				t.Errorf("%s: the %s (%d) still exists after runChild returned (alive %v)", scenario, role, pid, alive(pid))
				_ = unix.Kill(pid, unix.SIGKILL)
			}
		}
		if took > reapBudget {
			t.Errorf("%s: runChild took %s", scenario, took)
		}
	}
}

// TestRunChildKillsAChildThatLeftItsGroup (Fable I1): a child that
// moved itself into the handler's process group escapes the group
// kill; runChild kills the pid too, so cancelling returns
// context.Canceled at once and leaves nothing behind.
func TestRunChildKillsAChildThatLeftItsGroup(t *testing.T) {
	cfg, _ := fakeConfig(t, "join-parent-group")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	pid := 0
	w := &lineWriter{onLine: func(l string) {
		if n, ok := strings.CutPrefix(l, "pid "); ok {
			mu.Lock()
			pid, _ = strconv.Atoi(n)
			mu.Unlock()
		}
		if l == "ready" {
			cancel()
		}
	}}
	start := time.Now()
	_, err := runChildTo(ctx, cfg, cfg.FFmpeg, nil, "", w)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("runChild = %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > reapBudget/2 {
		t.Errorf("runChild took %s", d)
	}
	mu.Lock()
	defer mu.Unlock()
	if pid == 0 {
		t.Fatal("the fake printed no pid")
	}
	if exists(pid) {
		t.Errorf("the child (%d) still exists", pid)
		_ = unix.Kill(pid, unix.SIGKILL)
	}
}

// TestRunChildPdeathsig: when the handler itself dies (SIGKILL, so it
// cleans up nothing), the child it started dies too: Pdeathsig.
func TestRunChildPdeathsig(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	handler, err := startSelf("handler", pw)
	pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handler.Process.Kill(); _ = handler.Wait() })
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("no pid from the handler's child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "pid ")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = unix.Kill(pid, unix.SIGKILL)
		var ws unix.WaitStatus
		_, _ = unix.Wait4(pid, &ws, unix.WNOHANG, nil)
	})
	if err := handler.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = handler.Wait()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	give := time.NewTimer(10 * time.Second)
	defer give.Stop()
	for alive(pid) {
		select {
		case <-tick.C:
		case <-give.C:
			t.Fatalf("the child (%d) outlived its handler by 10 s", pid)
		}
	}
}

// TestRunChildSurvivesThreadExits: Pdeathsig fires when the thread
// that started the child exits, and the Go runtime ends a thread when a
// goroutine locked to it returns. runChild holds its thread from Start
// to the end of the wait (preflight F35), so goroutines that lock a
// thread and return while the child runs never take the child with
// them.
func TestRunChildSurvivesThreadExits(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := fakeConfig(t, "fifo")
	cfg.extraEnv = append(cfg.extraEnv, fakeFIFOEnv+"="+fifo)
	done := make(chan error, 1)
	go func() {
		_, err := runChild(context.Background(), cfg, cfg.FFmpeg, nil, "")
		done <- err
	}()
	// Opening the FIFO for writing waits for the child to open it.
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 16 {
		var wg sync.WaitGroup
		for range 128 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			}()
		}
		wg.Wait()
		runtime.Gosched()
	}
	w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runChild = %v: the child died with a thread", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runChild did not return")
	}
}

// TestRunChildOneAtATime: runChild's cleanup kills every child of the
// handler, so two runs never overlap: a second waits for the first.
func TestRunChildOneAtATime(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgA, _ := fakeConfig(t, "fifo")
	cfgA.extraEnv = append(cfgA.extraEnv, fakeFIFOEnv+"="+fifo)
	ready := make(chan struct{})
	var once sync.Once
	doneA := make(chan error, 1)
	go func() {
		_, err := runChildTo(context.Background(), cfgA, cfgA.FFmpeg, nil, "", &lineWriter{onLine: func(l string) {
			if l == "ready" {
				once.Do(func() { close(ready) })
			}
		}})
		doneA <- err
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the first child did not start")
	}
	cfgB, _ := fakeConfig(t, "env")
	doneB := make(chan error, 1)
	go func() {
		_, err := runChild(context.Background(), cfgB, cfgB.FFmpeg, nil, "")
		doneB <- err
	}()
	select {
	case err := <-doneB:
		t.Fatalf("a second runChild finished (%v) while the first child ran", err)
	case <-time.After(300 * time.Millisecond):
	}
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	for name, c := range map[string]chan error{"first": doneA, "second": doneB} {
		select {
		case err := <-c:
			if err != nil {
				t.Errorf("%s runChild: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s runChild did not return", name)
		}
	}
}

// TestRunChildEnvironmentIsExplicit: the child's environment is the
// fixed minimal one (plus the test's own entries), nothing of the
// handler's: not the payload, not a credential, not the parent's PATH.
func TestRunChildEnvironmentIsExplicit(t *testing.T) {
	t.Setenv(media.PayloadEnv, "secret-payload")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret-key")
	t.Setenv("PATH", "/secret/bin:/usr/bin")
	cfg, _ := fakeConfig(t, "env")
	var out bytes.Buffer
	if _, err := runChildTo(context.Background(), cfg, cfg.FFmpeg, nil, "", &out); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	tmp := filepath.Join(cfg.Scratch, "tmp")
	want := append([]string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + tmp, "TMPDIR=" + tmp}, cfg.extraEnv...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("child environment:\n got %q\nwant %q", got, want)
	}
	if strings.Contains(out.String(), "secret") {
		t.Errorf("the child saw a secret: %q", out.String())
	}
}

// TestRunChildOutcomes: exit 0 is nil; a non-zero exit or a death by
// signal is unreadable; a binary that will not start is engine_failed;
// a context that has already ended starts nothing.
// The stderr tail is the last 64 KiB.
func TestRunChildOutcomes(t *testing.T) {
	cfg, _ := fakeConfig(t, "env")
	if _, err := runChild(context.Background(), cfg, cfg.FFmpeg, nil, ""); err != nil {
		t.Errorf("exit 0: %v", err)
	}
	cfg, _ = fakeConfig(t, "fail")
	tail, err := runChild(context.Background(), cfg, cfg.FFmpeg, nil, "")
	if codeOf(err) != media.CodeUnreadable || !bytes.Contains(tail, []byte("Invalid data")) {
		t.Errorf("exit 1: %s, tail %q", codeOf(err), tail)
	}
	cfg, _ = fakeConfig(t, "noisy")
	tail, err = runChild(context.Background(), cfg, cfg.FFmpeg, nil, "")
	if codeOf(err) != media.CodeUnreadable || len(tail) != stderrTailBytes || !bytes.HasSuffix(tail, []byte("line 0999 "+strings.Repeat("x", 92)+"\n")) {
		t.Errorf("noisy: %s, %d-byte tail ending %q", codeOf(err), len(tail), tail[max(0, len(tail)-40):])
	}
	cfg, _ = fakeConfig(t, "pid-block")
	var pid int
	w := &lineWriter{onLine: func(l string) {
		if n, ok := strings.CutPrefix(l, "pid "); ok {
			pid, _ = strconv.Atoi(n)
			_ = unix.Kill(pid, unix.SIGSEGV)
		}
	}}
	if _, err := runChildTo(context.Background(), cfg, cfg.FFmpeg, nil, "", w); codeOf(err) != media.CodeUnreadable {
		t.Errorf("killed by a signal: %s", codeOf(err))
	}
	if _, err := runChild(context.Background(), cfg, filepath.Join(t.TempDir(), "none"), nil, ""); codeOf(err) != media.CodeEngineFailed {
		t.Errorf("no binary: %s", codeOf(err))
	}
	// A context already ended starts nothing: not even a start is
	// tried (which, for a missing binary, would be engine_failed).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runChild(ctx, cfg, filepath.Join(t.TempDir(), "none"), nil, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("ended context: %v, want context.Canceled", err)
	}
}

// TestStderrTail: the tail keeps the last n bytes across writes of any
// size.
func TestStderrTail(t *testing.T) {
	var all []byte
	tl := newTail(10)
	for i, s := range []string{"abc", "defghij", "k", "", "lmnopqrstuvwxyz0123", "45"} {
		_, _ = tl.Write([]byte(s))
		all = append(all, s...)
		want := all[max(0, len(all)-10):]
		if got := tl.Bytes(); !bytes.Equal(got, want) {
			t.Errorf("after write %d: %q, want %q", i, got, want)
		}
	}
}

// TestParentFromStat: the /proc/<pid>/stat parser takes the parent from
// after the last ")", so a command name holding ") S 1" cannot lie.
func TestParentFromStat(t *testing.T) {
	for _, c := range []struct {
		stat string
		want int
	}{
		{"123 (ffmpeg) S 77 123 123 0 -1", 77},
		{"123 (a) S 1 (b) R 9) S 42 1 1", 42},
		{"123 (x y) Z 5 0", 5},
		{"garbage", -1},
		{"1 (x) S", -1},
		{"1 (x) S notanumber", -1},
	} {
		if got := parentFromStat([]byte(c.stat)); got != c.want {
			t.Errorf("%q: %d, want %d", c.stat, got, c.want)
		}
	}
}
