package main

import (
	"bufio"
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// fakeStart is the clock the tests hand runDeadline as its start.
var fakeStart = time.Unix(1_800_000_000, 0)

func fixedNow() time.Time { return fakeStart }

func env(deadline, expiry string) func(string) string {
	return func(k string) string {
		switch k {
		case media.DeadlineEnv:
			return deadline
		case media.ExpiryEnv:
			return expiry
		}
		return ""
	}
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

// preStopped is a stop channel already holding SIGTERM. A call that
// should return at once must not reach the wait: if it did, it would
// answer DeadlineExitStopped instead.
func preStopped() chan os.Signal {
	c := make(chan os.Signal, 1)
	c <- syscall.SIGTERM
	return c
}

// await runs runDeadline in the background and gives its answer, failing
// the test if none comes within limit.
func await(t *testing.T, limit time.Duration, getenv func(string) string, now func() time.Time, stop <-chan os.Signal) (int, time.Duration) {
	t.Helper()
	done := make(chan int, 1)
	began := time.Now()
	go func() { done <- runDeadline(getenv, now, stop) }()
	select {
	case code := <-done:
		return code, time.Since(began)
	case <-time.After(limit):
		t.Fatalf("runDeadline did not return within %s", limit)
		return 0, 0
	}
}

// TestDeadlineExitsAtOnceWhenExpired: when the expiry less the stop grace
// is at or before the start, the container exits 0 at once (spec §5.5,
// astra R7-1: a task that waited in PENDING past its grant never
// converts). The stop channel already holds SIGTERM, so a version that
// reached the wait could answer 143; repeated so that a zero timer racing
// that SIGTERM would lose at least once.
func TestDeadlineExitsAtOnceWhenExpired(t *testing.T) {
	for _, c := range []struct{ name, expiry string }{
		{"long past", "1"},
		{"an hour ago", unix(fakeStart.Add(-time.Hour))},
		{"exactly the grace away", unix(fakeStart.Add(media.StopGrace))},
		{"inside the grace", unix(fakeStart.Add(media.StopGrace - time.Second))},
	} {
		for range 20 {
			if code := runDeadline(env("3000", c.expiry), fixedNow, preStopped()); code != media.DeadlineExitReached {
				t.Fatalf("%s: exit %d, want %d", c.name, code, media.DeadlineExitReached)
			}
		}
	}
}

// TestDeadlineBadInput: anything but a canonical decimal deadline in
// 1..3000 and a canonical decimal expiry in 1..maxExpiryUnix exits 3
// before any wait (the pending SIGTERM would otherwise answer 143).
func TestDeadlineBadInput(t *testing.T) {
	future := unix(fakeStart.Add(time.Hour))
	for _, c := range []struct{ name, deadline, expiry string }{
		{"empty deadline", "", future},
		{"zero deadline", "0", future},
		{"deadline over 3000", "3001", future},
		{"negative deadline", "-5", future},
		{"exponent deadline", "1e3", future},
		{"signed deadline", "+5", future},
		{"padded deadline", "05", future},
		{"spaced deadline", " 5", future},
		{"fractional deadline", "5.0", future},
		{"huge deadline", "99999999999999999999", future},
		{"unit deadline", "900s", future},
		{"non-number expiry", "900", "soon"},
		{"empty expiry", "900", ""},
		{"zero expiry", "900", "0"},
		{"negative expiry", "900", "-1"},
		{"signed expiry", "900", "+" + future},
		{"padded expiry", "900", "0" + future},
		{"RFC 3339 expiry", "900", fakeStart.Add(time.Hour).UTC().Format(time.RFC3339)},
		{"milliseconds expiry", "900", strconv.FormatInt(fakeStart.Add(time.Hour).UnixMilli(), 10)},
		{"expiry past year 9999", "900", strconv.FormatInt(maxExpiryUnix+1, 10)},
		{"int64 max expiry", "900", "9223372036854775807"},
		{"both empty", "", ""},
	} {
		if code := runDeadline(env(c.deadline, c.expiry), fixedNow, preStopped()); code != media.DeadlineExitBadInput {
			t.Errorf("%s (%q, %q): exit %d, want %d", c.name, c.deadline, c.expiry, code, media.DeadlineExitBadInput)
		}
	}
}

// TestDeadlinePlanExact pins both sides of the bound: the sleep is
// exactly the earlier of the relative deadline and the expiry less the
// 30 s grace, never more, and the wall end is exactly the expiry less
// the grace.
func TestDeadlinePlanExact(t *testing.T) {
	hour := fakeStart.Add(time.Hour)
	for _, c := range []struct {
		name, deadline, expiry string
		want                   deadlinePlan
	}{
		{"deadline 1", "1", unix(hour), deadlinePlan{Wait: true, Sleep: time.Second, WallEnd: hour.Add(-media.StopGrace)}},
		{"deadline 3000", "3000", unix(hour), deadlinePlan{Wait: true, Sleep: 3000 * time.Second, WallEnd: hour.Add(-media.StopGrace)}},
		{"expiry start+31s", "3000", unix(fakeStart.Add(31 * time.Second)), deadlinePlan{Wait: true, Sleep: time.Second, WallEnd: fakeStart.Add(time.Second)}},
		{"expiry start+30s", "3000", unix(fakeStart.Add(30 * time.Second)), deadlinePlan{Exit: media.DeadlineExitReached}},
		{"negative sleep", "3000", unix(fakeStart.Add(-time.Hour)), deadlinePlan{Exit: media.DeadlineExitReached}},
		{"bad input", "3001", unix(hour), deadlinePlan{Exit: media.DeadlineExitBadInput}},
	} {
		got := planDeadline(env(c.deadline, c.expiry), fixedNow)
		if got.Wait != c.want.Wait || got.Exit != c.want.Exit {
			t.Errorf("%s: wait %v exit %d, want wait %v exit %d", c.name, got.Wait, got.Exit, c.want.Wait, c.want.Exit)
			continue
		}
		if !c.want.Wait {
			continue
		}
		if got.Sleep != c.want.Sleep {
			t.Errorf("%s: sleep %s, want exactly %s", c.name, got.Sleep, c.want.Sleep)
		}
		if !got.WallEnd.Equal(c.want.WallEnd) {
			t.Errorf("%s: wall end %s, want %s", c.name, got.WallEnd, c.want.WallEnd)
		}
	}
}

// TestDeadlinePlanReadsTheClockOnce: the plan reads the start once.
// (The wait then reads the wall clock on each tick, see
// TestDeadlineWallClockJumpsForward.)
func TestDeadlinePlanReadsTheClockOnce(t *testing.T) {
	calls := 0
	now := func() time.Time {
		calls++
		return fakeStart.Add(time.Duration(calls-1) * time.Hour)
	}
	p := planDeadline(env("900", unix(fakeStart.Add(time.Hour))), now)
	if calls != 1 {
		t.Fatalf("now called %d times, want 1", calls)
	}
	if !p.Wait || p.Sleep != 900*time.Second {
		t.Fatalf("plan %+v, want a 900 s wait from the first reading", p)
	}
}

// TestDeadlineAcceptsTheBounds: the edges of the valid ranges reach the
// wait (and so answer the pending SIGTERM with 143).
func TestDeadlineAcceptsTheBounds(t *testing.T) {
	far := strconv.FormatInt(maxExpiryUnix, 10)
	for _, c := range []struct{ name, deadline, expiry string }{
		{"deadline 1", "1", far},
		{"deadline 3000", "3000", far},
		{"expiry at year 9999", "900", far},
		{"expiry an hour on", "900", unix(fakeStart.Add(time.Hour))},
	} {
		if code, _ := await(t, 5*time.Second, env(c.deadline, c.expiry), fixedNow, preStopped()); code != media.DeadlineExitStopped {
			t.Errorf("%s: exit %d, want %d (the wait)", c.name, code, media.DeadlineExitStopped)
		}
	}
}

// TestDeadlineStopped: SIGTERM during the wait (ECS stopping the task
// because codec finished) exits 143, which the console does not read as
// deadline_exceeded.
func TestDeadlineStopped(t *testing.T) {
	stop := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() { done <- runDeadline(env("3000", unix(fakeStart.Add(time.Hour))), fixedNow, stop) }()
	stop <- syscall.SIGTERM
	select {
	case code := <-done:
		if code != media.DeadlineExitStopped {
			t.Fatalf("exit %d, want %d", code, media.DeadlineExitStopped)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runDeadline did not return on SIGTERM")
	}
	if got := media.ClassifyStop("", nil, ptr(media.DeadlineExitStopped)); got == media.CodeDeadlineExceeded {
		t.Fatalf("a stopped deadline classifies as %s", got)
	}
}

func ptr(v int) *int { return &v }

// TestDeadlineReached: a 1 s deadline from the fake start returns 0 after
// the timer, not before, with no SIGTERM. The fake wall clock never
// moves, so only the monotonic leg can end it.
func TestDeadlineReached(t *testing.T) {
	code, took := await(t, 5*time.Second, env("1", unix(fakeStart.Add(time.Hour))), fixedNow, nil)
	if code != media.DeadlineExitReached {
		t.Fatalf("exit %d, want %d", code, media.DeadlineExitReached)
	}
	if took < time.Second {
		t.Fatalf("returned after %s, before the 1 s deadline", took)
	}
	if got := media.ClassifyStop("", nil, ptr(code)); got != media.CodeDeadlineExceeded {
		t.Fatalf("a reached deadline classifies as %s, want %s", got, media.CodeDeadlineExceeded)
	}
}

// handClock is a wall clock the test answers by hand: each now() call
// blocks until the test hands it a reading, so the test knows exactly
// which reading each tick saw.
type handClock chan time.Time

func (c handClock) now() time.Time { return <-c }

// read hands the wait's pending now() call the reading v.
func (c handClock) read(t *testing.T, v time.Time) {
	t.Helper()
	select {
	case c <- v:
	case <-time.After(5 * time.Second):
		t.Fatalf("the wait did not read the clock (reading %s)", v)
	}
}

// tickOnce hands the wait one tick. The tick channel is unbuffered, so a
// send that completes means the wait was still waiting.
func tickOnce(t *testing.T, tick chan<- time.Time, what string) {
	t.Helper()
	select {
	case tick <- time.Time{}:
	case <-time.After(5 * time.Second):
		t.Fatalf("the wait had already returned before the tick %s", what)
	}
}

// startWait runs waitDeadline in the background with a timer channel
// and a tick channel the test fires by hand.
func startWait(p deadlinePlan, now func() time.Time, timer, tick <-chan time.Time) <-chan int {
	done := make(chan int, 1)
	go func() { done <- waitDeadline(p, now, timer, tick, nil) }()
	return done
}

func awaitCode(t *testing.T, done <-chan int, limit time.Duration, what string) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(limit):
		t.Fatalf("the wait did not return %s within %s", what, limit)
		return 0
	}
}

// TestDeadlineWallClockJumpsForward: the wall clock jumps past the wall
// end mid-wait (a forward step, or a VM resumed after a pause); the wait
// exits 0 on the next tick, long before its hour-long monotonic timer.
// A tick 1 ns before the wall end does not end it.
func TestDeadlineWallClockJumpsForward(t *testing.T) {
	end := fakeStart.Add(time.Hour)
	c := make(handClock)
	tick := make(chan time.Time)
	// The timer channel never fires: only the wall leg can end it.
	done := startWait(deadlinePlan{Wait: true, Sleep: time.Hour, WallEnd: end}, c.now, make(chan time.Time), tick)

	tickOnce(t, tick, "1 ns before the wall end")
	c.read(t, end.Add(-time.Nanosecond))
	tickOnce(t, tick, "at the wall end") // completing proves the first tick did not end it
	c.read(t, end)
	if code := awaitCode(t, done, 5*time.Second, "at the wall end"); code != media.DeadlineExitReached {
		t.Fatalf("exit %d, want %d", code, media.DeadlineExitReached)
	}
}

// TestDeadlineWallClockStepsBack: a backward step cannot extend the run;
// the monotonic timer still ends it. Both legs are fired by hand: the
// tick reads a clock 24 h back (no exit), then the timer fires (exit 0).
// The real timer is TestDeadlineReached's.
func TestDeadlineWallClockStepsBack(t *testing.T) {
	c := make(handClock)
	timer, tick := make(chan time.Time), make(chan time.Time)
	done := startWait(deadlinePlan{Wait: true, Sleep: time.Hour, WallEnd: fakeStart.Add(time.Hour)}, c.now, timer, tick)
	tickOnce(t, tick, "after the backward step")
	c.read(t, fakeStart.Add(-24*time.Hour))
	tickOnce(t, timer, "of the timer") // completing proves the backward tick did not end it
	if code := awaitCode(t, done, 5*time.Second, "on the timer"); code != media.DeadlineExitReached {
		t.Fatalf("exit %d, want %d", code, media.DeadlineExitReached)
	}
}

// TestDeadlineWallLegThroughRun: runDeadline itself ticks. The fake wall
// clock reads the start once and then two hours on; with a 3000 s
// deadline and an hour's grant, only the wall leg can end the run
// within the 5 s limit (it ends after one wallCheckEvery).
func TestDeadlineWallLegThroughRun(t *testing.T) {
	var calls atomic.Int64
	now := func() time.Time {
		if calls.Add(1) == 1 {
			return fakeStart
		}
		return fakeStart.Add(2 * time.Hour)
	}
	code, _ := await(t, 5*time.Second, env("3000", unix(fakeStart.Add(time.Hour))), now, nil)
	if code != media.DeadlineExitReached {
		t.Fatalf("exit %d, want %d", code, media.DeadlineExitReached)
	}
}

// childEnv marks the re-executed test binary as the deadline command.
const childEnv = "CARLOS_MEDIA_TEST_DEADLINE_CHILD"

// TestDeadlineHelperProcess is the child of TestDeadlineSIGTERMProcess.
// Run normally, it does nothing.
func TestDeadlineHelperProcess(t *testing.T) {
	if os.Getenv(childEnv) != "1" {
		return
	}
	signalsReady = func() { os.Stdout.WriteString("ready\n") }
	os.Exit(dispatch([]string{media.DeadlineCommand}, io.Discard, io.Discard))
}

// TestDeadlineSIGTERMProcess re-executes the test binary as `deadline`
// with a 3000 s deadline, sends a real SIGTERM once the child has caught
// it, and expects the process to exit 143 by its own exit, not to die of
// the signal. It fails if signal.Notify is removed or names another
// signal, because the Go runtime then dies of the SIGTERM.
func TestDeadlineSIGTERMProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM on Windows")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDeadlineHelperProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), childEnv+"=1",
		media.DeadlineEnv+"=3000",
		media.ExpiryEnv+"="+strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	ready := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if sc.Text() == "ready" {
				ready <- true
				return
			}
		}
		ready <- false
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("the child closed its stdout without catching SIGTERM")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the child did not reach the wait within 10 s")
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the child did not exit within 10 s of SIGTERM")
	}
	st := cmd.ProcessState
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		t.Fatalf("the child died of %s; want exit %d through signal.Notify", ws.Signal(), media.DeadlineExitStopped)
	}
	if st.ExitCode() != media.DeadlineExitStopped {
		t.Fatalf("the child exited %d, want %d", st.ExitCode(), media.DeadlineExitStopped)
	}
}

// TestDeadlineDispatch: the binary's "deadline" command takes no
// argument and reads only the environment, and prints nothing. Other
// commands, and none, are refused with the usage line.
func TestDeadlineDispatch(t *testing.T) {
	run := func(env1, env2 string, args ...string) (int, string, string) {
		t.Setenv(media.DeadlineEnv, env1)
		t.Setenv(media.ExpiryEnv, env2)
		var stdout, stderr bytes.Buffer
		done := make(chan int, 1)
		go func() { done <- dispatch(args, &stdout, &stderr) }()
		select {
		case code := <-done:
			return code, stdout.String(), stderr.String()
		case <-time.After(5 * time.Second):
			t.Fatalf("dispatch(%q) did not return within 5 s", args)
			return 0, "", ""
		}
	}
	for _, c := range []struct {
		name, deadline, expiry string
		args                   []string
		want                   int
	}{
		// Neither variable set: bad input.
		{"unset", "", "", []string{media.DeadlineCommand}, media.DeadlineExitBadInput},
		// An expired grant: os.Getenv reached runDeadline.
		{"expired", "900", "1", []string{media.DeadlineCommand}, media.DeadlineExitReached},
		// The same values with an argument: refused before reading them.
		{"an argument", "900", "1", []string{media.DeadlineCommand, "900"}, media.DeadlineExitBadInput},
	} {
		code, out, errOut := run(c.deadline, c.expiry, c.args...)
		if code != c.want {
			t.Errorf("%s: dispatch(%q) = %d, want %d", c.name, c.args, code, c.want)
		}
		if out != "" || errOut != "" {
			t.Errorf("%s: dispatch(%q) printed %q / %q, want nothing", c.name, c.args, out, errOut)
		}
	}
	for _, args := range [][]string{nil, {"sleep"}, {"Deadline"}, {""}} {
		code, out, errOut := run("900", "1", args...)
		if code != exitUsage || out != "" || errOut != usageLine+"\n" {
			t.Errorf("dispatch(%q) = %d, %q / %q; want %d and the usage line", args, code, out, errOut, exitUsage)
		}
	}
}

// TestDeadlineCommandMatchesTheGate: the command the binary answers to
// is the one the refusal gate requires.
func TestDeadlineCommandMatchesTheGate(t *testing.T) {
	if media.EngineEntryPoint != "/usr/local/bin/carlos-media" || media.DeadlineCommand != "deadline" {
		t.Fatalf("gate expects %s %s; this binary is carlos-media deadline", media.EngineEntryPoint, media.DeadlineCommand)
	}
}

// TestDeadlineFilePrintsAndListensOnNothing: deadline.go imports only
// what a timer needs and never names stdout or stderr (spec §5.5:
// deadline listens on nothing).
func TestDeadlineFilePrintsAndListensOnNothing(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "deadline.go", nil, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		`"os"`: true, `"strconv"`: true, `"time"`: true,
		`"github.com/carlosframework/platform/internal/media"`: true,
	}
	for _, imp := range f.Imports {
		if !allowed[imp.Path.Value] {
			t.Errorf("deadline.go imports %s", imp.Path.Value)
		}
	}
	full, err := parser.ParseFile(token.NewFileSet(), "deadline.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(full, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "os" && x.Sel.Name != "Signal" {
				t.Errorf("deadline.go uses os.%s", x.Sel.Name)
			}
		case *ast.Ident:
			if x.Name == "print" || x.Name == "println" {
				t.Errorf("deadline.go calls %s", x.Name)
			}
		}
		return true
	})
}
