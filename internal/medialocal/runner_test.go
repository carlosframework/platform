//go:build linux

package medialocal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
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
	"github.com/carlosframework/platform/internal/mediahandler"
)

// The fake codec is the test binary re-executed with fakeEnv naming a
// scenario, passed through Runner.Env: TestMain runs the scenario in
// place of the tests.
const fakeEnv = "MEDIALOCAL_FAKE"

// runnerRootEnv is the runner scenario's scratch root.
const runnerRootEnv = "MEDIALOCAL_RUNNER_ROOT"

func TestMain(m *testing.M) {
	if scenario := os.Getenv(fakeEnv); scenario != "" {
		os.Exit(fakeCodec(scenario))
	}
	os.Exit(m.Run())
}

// fakeCodec runs one scenario and answers its exit code.
//
// A fake that ignores SIGTERM prints its "codec <pid>" line, the line
// the tests wait for before they signal it, only once its SIGTERM
// handler is installed and any grandchild has said the same of its own
// (startGrandchild). Printed earlier, a SIGTERM could arrive while the
// signal's default action still applied and end it at once (hosted CI,
// 3577bbed: Stop 30 ms after the start, codec exit 143).
//
//   - ignore-term: starts a grandchild in its own process group that
//     ignores SIGTERM too, prints "grandchild <pid>" and then
//     "codec <pid>" on stdout, which both hold open, and blocks
//     ignoring SIGTERM.
//   - grandchild: ignore-term's and move-group's child: ignores
//     SIGTERM, says so on its ready pipe (fd 3), and blocks.
//   - move-group: starts a grandchild leading a process group of its
//     own, with nothing of the codec's stdout, moves itself into that
//     group, prints both pids and blocks ignoring SIGTERM: the runner's
//     group signal no longer reaches it.
//   - alone: prints "codec <pid>" and blocks ignoring SIGTERM.
//   - runner: the test binary as a runner of one alone execution, the
//     codec's output on its own stdout; it waits to be killed.
//   - scratch: writes a file named after its payload in its scratch
//     directory and in TMPDIR, each created, never replaced, then exits 0.
//   - env: prints its arguments, then its environment, one a line.
func fakeCodec(scenario string) int {
	switch scenario {
	case "ignore-term":
		term := ignoreTerm()
		gpid, err := startGrandchild(false)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			return 1
		}
		fmt.Printf("grandchild %d\n", gpid)
		fmt.Printf("codec %d\n", os.Getpid())
		return blockOn(term)
	case "grandchild":
		term := ignoreTerm()
		ready := os.NewFile(3, "ready")
		if _, err := ready.Write([]byte{'r'}); err != nil {
			return 1
		}
		ready.Close()
		return blockOn(term)
	case "move-group":
		// A grandchild leads a group of its own and holds nothing of the
		// codec's; the codec then joins that group, leaving the one the
		// runner made for it, and blocks ignoring SIGTERM.
		term := ignoreTerm()
		gpid, err := startGrandchild(true)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			return 1
		}
		fmt.Printf("grandchild %d\n", gpid)
		if err := unix.Setpgid(0, gpid); err != nil {
			fmt.Fprintln(os.Stderr, "fake: setpgid:", err)
			return 4
		}
		if pgid, _ := unix.Getpgid(0); pgid != gpid {
			return 5
		}
		fmt.Printf("codec %d\n", os.Getpid())
		return blockOn(term)
	case "alone":
		term := ignoreTerm()
		fmt.Printf("codec %d\n", os.Getpid())
		return blockOn(term)
	case "runner":
		// The test binary as a runner: one execution of the alone codec,
		// its output on this process's stdout, then it waits to be killed.
		exe, err := os.Executable()
		if err != nil {
			return 1
		}
		r := New(exe, os.Getenv(runnerRootEnv))
		r.Env = []string{fakeEnv + "=alone"}
		r.Log = os.Stdout
		if _, err := r.Run(context.Background(), media.RunRequest{
			Execution: "exec-orphan", Payload: []byte("job"), DeadlineS: 600, GrantExpiry: time.Now().Add(time.Hour),
		}); err != nil {
			fmt.Fprintln(os.Stderr, "fake runner:", err)
			return 1
		}
		return blockOn(ignoreTerm())
	case "scratch":
		name := os.Getenv(media.PayloadEnv)
		// The handler's own rule: the scratch is CARLOS_MEDIA_SCRATCH,
		// else /scratch.
		scratch := os.Getenv(mediahandler.ScratchEnv)
		if scratch == "" {
			scratch = mediahandler.DefaultScratch
		}
		tmp := os.Getenv("TMPDIR")
		if name == "" || tmp == "" {
			return 2
		}
		for _, dir := range []string{scratch, tmp} {
			f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				fmt.Fprintln(os.Stderr, "fake:", err)
				return 3
			}
			f.Close()
		}
		return 0
	case "env":
		fmt.Println(strings.Join(os.Args, " "))
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
		return 0
	}
	return 98
}

// ignoreTerm makes SIGTERM caught, from its return on: Notify installs
// the handler before it returns, so a SIGTERM after this never takes the
// default action. blockOn drains the channel.
func ignoreTerm() chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM)
	return c
}

// blockOn waits on c forever, dropping each SIGTERM: only SIGKILL ends
// the process.
func blockOn(c chan os.Signal) int {
	for range c {
	}
	return 0
}

// startGrandchild starts the grandchild scenario, in a process group of
// its own when ownGroup (with nothing of the codec's stdout), else in
// the codec's group holding its stdout, and returns once the grandchild
// has said, on a ready pipe, that it ignores SIGTERM.
func startGrandchild(ownGroup bool) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer rd.Close()
	g := exec.Command(exe)
	g.Env = append(os.Environ(), fakeEnv+"=grandchild")
	g.ExtraFiles = []*os.File{wr} // fd 3 in the grandchild
	if ownGroup {
		g.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		g.Stdout = os.Stdout
	}
	err = g.Start()
	wr.Close()
	if err != nil {
		return 0, err
	}
	// A byte, or EOF if the grandchild died first: the deadline is the
	// test's (watchOutput waits for the codec's line under a context).
	if n, _ := rd.Read(make([]byte, 1)); n != 1 {
		return 0, errors.New("the grandchild ended before it ignored SIGTERM")
	}
	return g.Process.Pid, nil
}

// newTestRunner is a runner of the test binary as the fake codec running
// scenario, with a scratch root of its own, closed when the test ends.
func newTestRunner(t *testing.T, scenario string) *Runner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := New(exe, t.TempDir())
	r.Env = []string{fakeEnv + "=" + scenario}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return r
}

// ignoring is a running fake codec: the pids it printed (grandchild 0
// when it has none), when its ready line ("codec <pid>", printed once it
// and its grandchild ignore SIGTERM) was read, and a channel closed once
// every process holding its stdout has exited.
type ignoring struct {
	codec, grandchild int
	ready             time.Time
	gone              chan struct{}
}

// readyBefore fails the test when ig was not ready by deadline: a
// SIGTERM sent before then may have met the signal's default action,
// so what follows would not test the runner. Only a starved machine
// gets here; it says so rather than failing as a runner bug.
func readyBefore(t *testing.T, ig ignoring, deadline time.Time) {
	t.Helper()
	if ig.ready.After(deadline) {
		t.Fatalf("the fake codec was ready %s after its deadline: the machine is too loaded for this test", ig.ready.Sub(deadline))
	}
}

// runIgnoring starts an execution of r's scenario with deadlineS and
// reads its pids (watchOutput).
func runIgnoring(t *testing.T, r *Runner, execution string, deadlineS int64) (string, ignoring) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Log = pw
	arn, err := r.Run(context.Background(), media.RunRequest{
		Execution: execution, Payload: []byte("job"), DeadlineS: deadlineS, GrantExpiry: time.Now().Add(time.Hour),
	})
	pw.Close() // the codec and its descendants hold their own copies
	if err != nil {
		pr.Close()
		t.Fatalf("Run: %v", err)
	}
	return arn, watchOutput(t, pr)
}

// watchOutput reads a fake codec's pids from pr, up to its "codec <pid>"
// line, then drains pr: gone closes at its EOF, once every process
// holding the write end has exited. The codec and any grandchild still
// alive when the test ends get SIGKILL.
func watchOutput(t *testing.T, pr *os.File) ignoring {
	t.Helper()
	ig := ignoring{gone: make(chan struct{})}
	pids := make(chan [2]int, 1)
	go func() {
		defer close(ig.gone)
		defer pr.Close()
		var got [2]int
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			role, pid, _ := strings.Cut(sc.Text(), " ")
			n, _ := strconv.Atoi(pid)
			if role == "grandchild" {
				got[1] = n
				continue
			}
			if role == "codec" {
				got[0] = n
				break
			}
		}
		pids <- got
		io.Copy(io.Discard, pr)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case got := <-pids:
		ig.codec, ig.grandchild, ig.ready = got[0], got[1], time.Now()
	case <-ctx.Done():
		t.Fatal("the fake codec was not ready within 10 s")
	}
	if ig.codec <= 0 {
		t.Fatalf("the fake codec ended before it reported its pid (grandchild %d)", ig.grandchild)
	}
	t.Cleanup(func() {
		if ig.grandchild > 0 {
			_ = unix.Kill(ig.grandchild, unix.SIGKILL)
		}
		_ = unix.Kill(ig.codec, unix.SIGKILL)
	})
	return ig
}

// waitGone answers how long after since every process of ig exited, or
// fails the test when that is not by limit.
func waitGone(t *testing.T, ig ignoring, since time.Time, limit time.Duration, what string) time.Duration {
	t.Helper()
	timer := time.NewTimer(time.Until(since.Add(limit)))
	defer timer.Stop()
	select {
	case <-ig.gone:
		return time.Since(since)
	case <-timer.C:
		t.Fatalf("%s: the codec or its grandchild still runs %s after the start", what, limit)
		return 0
	}
}

// describeOne describes arn, which must be found.
func describeOne(t *testing.T, r *Runner, arn string) media.Task {
	t.Helper()
	found, missing, err := r.Describe(context.Background(), []string{arn})
	if err != nil || len(missing) != 0 || len(found) != 1 {
		t.Fatalf("Describe(%s) = %+v, missing %v, %v", arn, found, missing, err)
	}
	return found[0]
}

func waitTask(t *testing.T, r *Runner, arn string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Wait(ctx, arn); err != nil {
		t.Fatalf("Wait(%s): %v", arn, err)
	}
}

func exitOf(p *int) string {
	if p == nil {
		return "none"
	}
	return strconv.Itoa(*p)
}

// reaped fails the test when pid is still a process, a zombie included:
// the runner reaps its codec.
func reaped(t *testing.T, pid int) {
	t.Helper()
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("the codec %d is still a process (kill 0: %v): not reaped", pid, err)
	}
}

// TestRunnerDeadlineEndsAnIgnoringChild: a codec that ignores SIGTERM,
// with a grandchild in its process group that ignores it too, is gone,
// both of them, within the deadline plus the grace plus 1 s, and not
// before the deadline plus the grace: SIGTERM to the group at the
// deadline, SIGKILL to the group once the grace has passed. The deadline
// is described reached (0) and the codec killed (137), and it is reaped.
// The fake must be ready (ignoring SIGTERM) before the deadline, which is
// 2 s so that a loaded machine has time to start it.
func TestRunnerDeadlineEndsAnIgnoringChild(t *testing.T) {
	r := newTestRunner(t, "ignore-term")
	r.Grace = time.Second
	const deadline = 2 * time.Second
	start := time.Now()
	arn, ig := runIgnoring(t, r, "exec-deadline", int64(deadline/time.Second))
	readyBefore(t, ig, start.Add(deadline))
	took := waitGone(t, ig, start, deadline+r.Grace+time.Second, "deadline")
	if took < deadline+r.Grace {
		t.Fatalf("gone %s after the start, before the deadline plus the grace", took)
	}
	waitTask(t, r, arn)
	task := describeOne(t, r, arn)
	if !task.Stopped || exitOf(task.DeadlineExit) != "0" || exitOf(task.CodecExit) != "137" || task.StopCode != StopEssentialExited || task.StartedBy != "exec-deadline" {
		t.Fatalf("described %+v (codec %s, deadline %s)", task, exitOf(task.CodecExit), exitOf(task.DeadlineExit))
	}
	if ran := task.StoppedAt.Sub(task.StartedAt); ran < deadline+r.Grace || ran > deadline+r.Grace+time.Second {
		t.Fatalf("ran %s", ran)
	}
	reaped(t, ig.codec)
}

// TestRunnerStopEndsLikeTheTimer: Stop is the timer's SIGTERM, grace and
// SIGKILL to the group, described stopped by the console (143). Stop is
// called only once the fake is ready, that is ignoring SIGTERM.
func TestRunnerStopEndsLikeTheTimer(t *testing.T) {
	r := newTestRunner(t, "ignore-term")
	r.Grace = time.Second
	arn, ig := runIgnoring(t, r, "exec-stop", 600)
	stopped := time.Now()
	if err := r.Stop(context.Background(), arn, "test"); err != nil {
		t.Fatal(err)
	}
	if took := waitGone(t, ig, stopped, r.Grace+time.Second, "stop"); took < r.Grace {
		t.Fatalf("gone %s after Stop, before the grace", took)
	}
	waitTask(t, r, arn)
	task := describeOne(t, r, arn)
	if !task.Stopped || exitOf(task.DeadlineExit) != "143" || exitOf(task.CodecExit) != "137" || task.StopCode != StopUserInitiated {
		t.Fatalf("described %+v (codec %s, deadline %s)", task, exitOf(task.CodecExit), exitOf(task.DeadlineExit))
	}
	reaped(t, ig.codec)
	// Stopping a stopped task, or one the runner never ran, is success.
	for _, a := range []string{arn, arnOf("never")} {
		if err := r.Stop(context.Background(), a, "again"); err != nil {
			t.Fatalf("Stop(%s): %v", a, err)
		}
	}
}

// TestRunnerDeadlineEndsACodecThatMovedGroup: a codec that leaves the
// process group the runner made for it, joining another, and ignores
// SIGTERM is still gone within the deadline plus the grace plus 1 s:
// the runner signals the codec itself as well as its group (Astra T13
// P1). Its grandchild, which left the group, is outside the runner's
// scope (package doc) and is killed by the test. As in the test above,
// the fake must be ready before the 2 s deadline.
func TestRunnerDeadlineEndsACodecThatMovedGroup(t *testing.T) {
	r := newTestRunner(t, "move-group")
	r.Grace = time.Second
	const deadline = 2 * time.Second
	start := time.Now()
	arn, ig := runIgnoring(t, r, "exec-moved", int64(deadline/time.Second))
	readyBefore(t, ig, start.Add(deadline))
	if ig.grandchild <= 0 {
		t.Fatalf("the fake reported no grandchild: %+v", ig)
	}
	waitGone(t, ig, start, deadline+r.Grace+time.Second, "moved group")
	waitTask(t, r, arn)
	task := describeOne(t, r, arn)
	if !task.Stopped || exitOf(task.DeadlineExit) != "0" || exitOf(task.CodecExit) != "137" {
		t.Fatalf("described %+v (codec %s, deadline %s)", task, exitOf(task.CodecExit), exitOf(task.DeadlineExit))
	}
	reaped(t, ig.codec)
}

// TestRunnerCodecDiesWithTheRunner: a process running a runner is
// killed with SIGKILL, so nothing of the runner's own runs; the codec it
// started is gone within 5 s, as its parent-death signal (SIGKILL)
// promises (Astra T13 P1). The codec's stdout is the test's pipe, whose
// EOF is the codec's exit.
func TestRunnerCodecDiesWithTheRunner(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	runner := exec.Command(exe)
	runner.Env = append(os.Environ(), fakeEnv+"=runner", runnerRootEnv+"="+t.TempDir())
	runner.Stdout = pw
	if err := runner.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	reapRunner := sync.OnceFunc(func() { _ = runner.Wait() })
	t.Cleanup(func() {
		_ = runner.Process.Kill()
		reapRunner()
	})
	ig := watchOutput(t, pr)
	if err := runner.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	reapRunner()
	killed := time.Now()
	waitGone(t, ig, killed, 5*time.Second, "runner killed")
}

// TestRunnerCodecOutlivesItsCallersThread: a parent-death signal
// follows the thread that started the child, and Go ends a thread when
// a goroutine locked to it returns. Run is called from such goroutines,
// which then return: every codec is still running a second later, since
// the runner starts each on a thread of its own, held until the reap,
// never on its caller's. There are four callers because Go parks the
// main thread rather than end it, and at most one can have run there.
func TestRunnerCodecOutlivesItsCallersThread(t *testing.T) {
	r := newTestRunner(t, "alone")
	var codecs []ignoring
	for i := range 4 {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Log = pw
		called := make(chan error, 1)
		go func() {
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			_, err := r.Run(context.Background(), media.RunRequest{
				Execution: fmt.Sprintf("exec-threads-%d", i), Payload: []byte("job"), DeadlineS: 600, GrantExpiry: time.Now().Add(time.Hour),
			})
			called <- err
		}()
		err = <-called
		pw.Close()
		if err != nil {
			pr.Close()
			t.Fatalf("Run: %v", err)
		}
		codecs = append(codecs, watchOutput(t, pr))
	}
	alive := time.NewTimer(time.Second)
	defer alive.Stop()
	<-alive.C
	for _, ig := range codecs {
		select {
		case <-ig.gone:
			t.Errorf("the codec %d died when the thread that called Run ended", ig.codec)
		default: // still running; Close kills it
		}
	}
}

// entries lists dir's names, sorted; none when it does not exist.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range des {
		out = append(out, d.Name())
	}
	return out
}

// TestRunnerScratchIsPerExecution: two executions each get a fresh 0700
// directory under the scratch root, write only there (their TMPDIR is
// inside it) and nothing under /scratch; Describe of a stopped task
// removes its directory.
func TestRunnerScratchIsPerExecution(t *testing.T) {
	r := newTestRunner(t, "scratch")
	before := entries(t, mediahandler.DefaultScratch)
	jobs := map[string]string{} // ARN → payload
	for _, job := range []string{"job-a", "job-b"} {
		arn, err := r.Run(context.Background(), media.RunRequest{
			Execution: "exec-" + job, Payload: []byte(job), DeadlineS: 600, GrantExpiry: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		jobs[arn] = job
	}
	for arn := range jobs {
		waitTask(t, r, arn)
	}
	dirs := entries(t, r.ScratchRoot)
	if len(dirs) != 2 {
		t.Fatalf("scratch root holds %v, want one directory per execution", dirs)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		path := filepath.Join(r.ScratchRoot, d)
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, %v", d, fi.Mode(), err)
		}
		got := entries(t, path)
		if len(got) != 2 || got[1] != "tmp" {
			t.Fatalf("%s holds %v, want its own job file and tmp", d, got)
		}
		if tmp := entries(t, filepath.Join(path, "tmp")); !slices.Equal(tmp, got[:1]) {
			t.Fatalf("%s/tmp holds %v, want %v", d, tmp, got[:1])
		}
		seen[got[0]] = true
	}
	if !seen["job-a"] || !seen["job-b"] {
		t.Fatalf("job files %v", seen)
	}
	if after := entries(t, mediahandler.DefaultScratch); !slices.Equal(after, before) {
		t.Fatalf("%s held %v and now %v", mediahandler.DefaultScratch, before, after)
	}
	for arn := range jobs {
		task := describeOne(t, r, arn)
		if !task.Stopped || exitOf(task.CodecExit) != "0" || exitOf(task.DeadlineExit) != "143" || task.StopCode != StopEssentialExited {
			t.Fatalf("described %+v (codec %s, deadline %s)", task, exitOf(task.CodecExit), exitOf(task.DeadlineExit))
		}
	}
	if left := entries(t, r.ScratchRoot); len(left) != 0 {
		t.Fatalf("scratch root holds %v after both were described stopped", left)
	}
}

// syncBuffer is a bytes.Buffer safe for the copy goroutine and a reader.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestRunnerCodecEnvironment: the codec runs as `<binary> codec` with
// the payload, PATH, its scratch and TMPDIR in it, the test's extras,
// and nothing of the runner's own environment; an extra cannot replace
// one of the runner's variables.
func TestRunnerCodecEnvironment(t *testing.T) {
	t.Setenv("MEDIALOCAL_CANARY", "the runner's own environment")
	r := newTestRunner(t, "env")
	r.Env = append(r.Env, "TMPDIR=/elsewhere", media.PayloadEnv+"=not the payload")
	var out syncBuffer
	r.Log = &out
	arn, err := r.Run(context.Background(), media.RunRequest{Execution: "exec-env", Payload: []byte(`{"v":1}`), DeadlineS: 600, GrantExpiry: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, r, arn)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) == 0 || lines[0] != r.Binary+" codec" {
		t.Fatalf("arguments %q", lines)
	}
	env := lines[1:]
	slices.Sort(env)
	dirs := entries(t, r.ScratchRoot)
	if len(dirs) != 1 {
		t.Fatalf("scratch root holds %v", dirs)
	}
	scratch := filepath.Join(r.ScratchRoot, dirs[0])
	want := []string{
		media.PayloadEnv + `={"v":1}`,
		mediahandler.ScratchEnv + "=" + scratch,
		fakeEnv + "=env",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"TMPDIR=" + filepath.Join(scratch, "tmp"),
	}
	slices.Sort(want)
	if !slices.Equal(env, want) {
		t.Fatalf("the codec's environment is\n%s\nwant\n%s", strings.Join(env, "\n"), strings.Join(want, "\n"))
	}
}

// TestRunnerRunIsIdempotent: a second Run of an execution answers its
// task and starts nothing; an ARN the runner never made is missing.
func TestRunnerRunIsIdempotent(t *testing.T) {
	r := newTestRunner(t, "scratch")
	req := media.RunRequest{Execution: "exec-once", Payload: []byte("job-once"), DeadlineS: 600, GrantExpiry: time.Now().Add(time.Hour)}
	arn, err := r.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.Run(context.Background(), req)
	if err != nil || again != arn {
		t.Fatalf("second Run = %q, %v; want %q", again, err, arn)
	}
	waitTask(t, r, arn)
	if dirs := entries(t, r.ScratchRoot); len(dirs) != 1 {
		t.Fatalf("scratch root holds %v, want one execution's", dirs)
	}
	found, missing, err := r.Describe(context.Background(), []string{arn, arnOf("never")})
	if err != nil || len(found) != 1 || !slices.Equal(missing, []string{arnOf("never")}) {
		t.Fatalf("Describe = %+v, %v, %v", found, missing, err)
	}
	task, ok, err := r.ListByStartedBy(context.Background(), "exec-once")
	if err != nil || !ok || task.ARN != arn || !task.Stopped {
		t.Fatalf("ListByStartedBy = %+v, %v, %v", task, ok, err)
	}
	if _, ok, err := r.ListByStartedBy(context.Background(), "never"); ok || err != nil {
		t.Fatalf("ListByStartedBy(never) = %v, %v", ok, err)
	}
	var rej *media.Rejected
	if _, err := r.Run(context.Background(), media.RunRequest{Execution: "exec-empty"}); !errors.As(err, &rej) {
		t.Fatalf("Run with no payload: %v", err)
	}
}
