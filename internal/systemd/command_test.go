package systemd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeSystemctl puts scripts named systemctl and journalctl first on PATH
// and points SystemctlAbsolute at the systemctl one. Each records its pid
// in dir/pid and then runs body. Nothing here runs the real programs.
func fakeSystemctl(t *testing.T, body string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := "#!/bin/sh\necho $$ > " + filepath.Join(dir, "pid") + "\n" + body + "\n"
	for _, name := range []string{"systemctl", "journalctl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := programPaths[SystemctlAbsolute]
	programPaths[SystemctlAbsolute] = filepath.Join(dir, "systemctl")
	t.Cleanup(func() { programPaths[SystemctlAbsolute] = old })
	return dir
}

// hang is a fake that never answers: exec replaces the shell, so the kill
// reaches the process holding the pipes.
const hang = "exec sleep 600"

// gone reports whether the fake's recorded process no longer exists: the
// kill reached it (and Wait reaped it).
func gone(t *testing.T, dir string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatalf("the fake never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// A query that hangs is killed at the bound, and the error says which verb
// and unit, is a timeout, and is temporary. The bound is QueryTimeout's
// class; the test hands bounded a short one so it need not wait 30 s.
func TestHungQueryIsKilledAtTheBound(t *testing.T) {
	dir := fakeSystemctl(t, hang)
	const bound = 300 * time.Millisecond
	c := Command(Systemctl, "show", "-p", "MainPID", "--value", "carlos-app@shop.example.com.service")
	if c.bound() != QueryTimeout {
		t.Fatalf("show's bound is %s, want QueryTimeout", c.bound())
	}
	start := time.Now()
	_, err := bounded(context.Background(), programPaths[Systemctl], c.args, bound, func(cmd *exec.Cmd) ([]byte, error) { return cmd.Output() }, c.describe)
	took := time.Since(start)
	var te *TimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("err = %v (%T), want a *TimeoutError", err, err)
	}
	if took < bound || took > bound+killWait+time.Second {
		t.Fatalf("returned after %s, want at the %s bound", took, bound)
	}
	want := "systemctl show carlos-app@shop.example.com.service: no answer within 300ms; killed"
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !te.Timeout() || !te.Temporary() {
		t.Fatal("a TimeoutError must read as a temporary deadline")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		t.Fatal("a TimeoutError must not expose the kill's exit status as an answer")
	}
	if !gone(t, dir) {
		t.Fatal("the hung systemctl is still running")
	}
}

// journalctl is bounded the same way, and its error names the unit it read.
func TestHungJournalctlIsKilledAtTheBound(t *testing.T) {
	dir := fakeSystemctl(t, hang)
	c := Command(Journalctl, "-u", "carlos-edge.service", "-o", "cat", "-n", "20", "--no-pager")
	if c.bound() != QueryTimeout {
		t.Fatalf("journalctl bound %s, want QueryTimeout", c.bound())
	}
	_, err := bounded(context.Background(), programPaths[Journalctl], c.args, 200*time.Millisecond, func(cmd *exec.Cmd) ([]byte, error) { return cmd.Output() }, c.describe)
	want := "journalctl -u carlos-edge.service: no answer within 200ms; killed"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if !gone(t, dir) {
		t.Fatal("the hung journalctl is still running")
	}
}

// A verb that changes state gets no deadline of its own: killing systemctl
// does not cancel systemd's job, so a timed-out restart is an unknown
// outcome no caller handles yet. It runs under the caller's context alone,
// as it did before this package: a caller deadline still kills it, with
// os/exec's error and no TimeoutError.
func TestMutatingVerbHasOnlyTheCallersDeadline(t *testing.T) {
	for _, args := range [][]string{
		{"restart", "u"}, {"try-restart", "u"}, {"start", "--no-block", "u"}, {"stop", "u"},
		{"reload", "u"}, {"daemon-reload"}, {"reset-failed", "u"}, {"enable", "u"}, {"set-property", "u", "X=1"}, nil,
	} {
		if b := Command(Systemctl, args...).bound(); b != 0 {
			t.Errorf("%v: bound %s, want none", args, b)
		}
	}
	fakeSystemctl(t, hang)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := Command(SystemctlAbsolute, "restart", "carlos-edge.service").Run(ctx, nil, nil)
	var te *TimeoutError
	var ee *exec.ExitError
	if errors.As(err, &te) || !errors.As(err, &ee) {
		t.Fatalf("err = %v (%T), want the killed process's *exec.ExitError from the caller's deadline", err, err)
	}
}

// SystemctlAbsolute runs the absolute path with no PATH lookup.
func TestAbsoluteSystemctlRunsTheFixedPath(t *testing.T) {
	fakeSystemctl(t, `echo "abs $*"`)
	t.Setenv("PATH", "/nonexistent")
	c := Command(SystemctlAbsolute, "show", "carlos-edge.service")
	c.Env = []string{"PATH=/usr/bin:/bin"}
	var out strings.Builder
	if err := c.Run(context.Background(), &out, nil); err != nil || out.String() != "abs show carlos-edge.service\n" {
		t.Fatalf("out = %q, err = %v", out.String(), err)
	}
}

// A caller whose own deadline ends a query first gets os/exec's error, as
// before the helper: the bound did not end it.
func TestCallerDeadlineKeepsExecError(t *testing.T) {
	fakeSystemctl(t, hang)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := Command(Systemctl, "show", "-p", "MainPID", "--value", "carlos-edge.service").Output(ctx)
	var te *TimeoutError
	if err == nil || errors.As(err, &te) {
		t.Fatalf("err = %v, want os/exec's error, not a TimeoutError", err)
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v (%T), want the killed process's *exec.ExitError", err, err)
	}
}

// Everything that is not a timeout is exec.Cmd's: output, exit status and
// stderr on the ExitError.
func TestAnswersPassThrough(t *testing.T) {
	fakeSystemctl(t, `echo "args: $*"; echo complaint >&2; exit 3`)
	out, err := Command(Systemctl, "is-active", "carlos-adopt.timer").Output(context.Background())
	if string(out) != "args: is-active carlos-adopt.timer\n" {
		t.Fatalf("stdout = %q", out)
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || strings.TrimSpace(string(ee.Stderr)) != "complaint" {
		t.Fatalf("err = %v, want exit 3 with stderr", err)
	}
	out, err = Command(Systemctl, "try-restart", "x.service").CombinedOutput(context.Background())
	if !strings.Contains(string(out), "complaint") || err == nil {
		t.Fatalf("combined = %q, %v", out, err)
	}
	out, err = Command(Journalctl, "-u", "x.service").Output(context.Background())
	if string(out) != "args: -u x.service\n" || err == nil {
		t.Fatalf("journal = %q, %v", out, err)
	}
	if _, err := Command(Program(99), "show").Output(context.Background()); err == nil {
		t.Fatal("an unknown program ran")
	}
}

func TestBoundPerVerb(t *testing.T) {
	cases := []struct {
		program Program
		args    []string
		want    time.Duration
	}{
		{Systemctl, []string{"show", "-p", "MainPID", "--value", "u"}, QueryTimeout},
		{Systemctl, []string{"--no-pager", "list-units", "--all", "carlos-*"}, QueryTimeout},
		{Systemctl, []string{"is-active", "a", "b"}, QueryTimeout},
		{Systemctl, []string{"is-enabled", "a"}, QueryTimeout},
		{Systemctl, []string{"cat", "--no-pager", "u"}, QueryTimeout},
		{SystemctlAbsolute, []string{"list-jobs", "--plain"}, QueryTimeout},
		{Journalctl, []string{"-u", "u"}, QueryTimeout},
		{Systemctl, []string{"restart", "u"}, 0},
		{Systemctl, []string{"daemon-reload"}, 0},
	}
	for _, c := range cases {
		if got := Command(c.program, c.args...).bound(); got != c.want {
			t.Errorf("%v: bound %s, want %s", c.args, got, c.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	cases := []struct {
		args  []string
		verb  string
		units []string
	}{
		{[]string{"show", "-p", "Id,LoadState", "a.service", "b.service"}, "show", []string{"a.service", "b.service"}},
		{[]string{"show", "--property=MainPID", "--value", "carlos-edge.service"}, "show", []string{"carlos-edge.service"}},
		{[]string{"-p", "X", "show", "u"}, "show", []string{"u"}},
		{[]string{"kill", "--kill-whom=all", "--signal=SIGKILL", "u"}, "kill", []string{"u"}},
		{[]string{"daemon-reload"}, "daemon-reload", nil},
	}
	for _, c := range cases {
		verb, units := describe(c.args)
		if verb != c.verb || !reflect.DeepEqual(units, c.units) {
			t.Errorf("%v: %q %q, want %q %q", c.args, verb, units, c.verb, c.units)
		}
	}
	if got := journalUnits([]string{"--no-pager", "--unit=a", "-u", "b", "-uc"}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("journalUnits = %q", got)
	}
}
