//go:build linux

package instanceexec

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stopChild starts a shell that records each SIGTERM in its own file and,
// unless ignore, exits 0 on the first one.
func stopChild(t *testing.T, ignore bool) (*exec.Cmd, string, chan struct{}) {
	t.Helper()
	got := t.TempDir() + "/terms"
	on := `echo term >>"$0"; exit 0`
	if ignore {
		on = `echo term >>"$0"`
	}
	child := exec.Command("sh", "-c", "trap '"+on+"' TERM; : >\"$0.up\"; while :; do sleep 0.02; done", got)
	if err := child.Start(); err != nil {
		t.Skip("no sh:", err)
	}
	reaped := make(chan struct{})
	go func() { _ = child.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = child.Process.Kill(); <-reaped })
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, err := os.Stat(got + ".up"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child never set its trap")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return child, got, reaped
}

func terms(t *testing.T, path string) int {
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "term\n")
}

func sameCgroup(int) (string, error) { return "0::/unit", nil }

// One SIGTERM, then the helper waits for the exit and returns.
func TestStopMainSignalsOnceAndWaits(t *testing.T) {
	child, got, reaped := stopChild(t, false)
	began := time.Now()
	if code := stopMain([]string{strconv.Itoa(child.Process.Pid)}, 5*time.Second, sameCgroup); code != 0 {
		t.Fatalf("exit %d", code)
	}
	<-reaped
	if n := terms(t, got); n != 1 {
		t.Errorf("child got %d SIGTERMs, want 1", n)
	}
	if time.Since(began) > 3*time.Second {
		t.Errorf("the helper did not return when the main process exited: %s", time.Since(began))
	}
}

// A main process that ignores SIGTERM gets one, then SIGKILL at the
// deadline (#528: never a second SIGTERM from systemd's own phase).
func TestStopMainKillsAtTheDeadline(t *testing.T) {
	child, got, reaped := stopChild(t, true)
	began := time.Now()
	if code := stopMain([]string{strconv.Itoa(child.Process.Pid)}, 700*time.Millisecond, sameCgroup); code != 0 {
		t.Fatalf("exit %d", code)
	}
	<-reaped
	if el := time.Since(began); el < 600*time.Millisecond || el > 4*time.Second {
		t.Errorf("killed after %s, want about the 700ms budget", el)
	}
	if n := terms(t, got); n != 1 {
		t.Errorf("child got %d SIGTERMs, want 1", n)
	}
	if ws := child.ProcessState.Sys().(syscall.WaitStatus); !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("child ended %v, want SIGKILL", child.ProcessState)
	}
}

// A process in another cgroup is never signalled: the PID is not this
// unit's main process (reused, or a wrong argument).
func TestStopMainRefusesAnotherCgroup(t *testing.T) {
	child, got, _ := stopChild(t, false)
	other := func(pid int) (string, error) {
		if pid == child.Process.Pid {
			return "0::/elsewhere", nil
		}
		return "0::/unit", nil
	}
	if code := stopMain([]string{strconv.Itoa(child.Process.Pid)}, time.Second, other); code != 0 {
		t.Fatalf("exit %d", code)
	}
	time.Sleep(100 * time.Millisecond)
	if n := terms(t, got); n != 0 {
		t.Errorf("a process in another cgroup got %d SIGTERMs", n)
	}
	if child.ProcessState != nil {
		t.Error("a process in another cgroup was stopped")
	}
}

// No main process (systemd expands an empty $MAINPID), a gone one, the
// helper's own PID, PID 1 and junk: nothing is signalled and the stop
// carries on as today.
func TestStopMainArguments(t *testing.T) {
	gone := exec.Command("true")
	_ = gone.Run()
	for _, args := range [][]string{nil, {""}, {strconv.Itoa(gone.Process.Pid)}, {strconv.Itoa(os.Getpid())}, {"1"}, {"0"}, {"-5"}} {
		if code := stopMain(args, time.Second, sameCgroup); code != 0 {
			t.Errorf("%q: exit %d, want 0 (nothing to stop)", args, code)
		}
	}
	for _, args := range [][]string{{"x"}, {"1", "2"}} {
		if code := stopMain(args, time.Second, sameCgroup); code != 2 {
			t.Errorf("%q: exit %d, want the usage code 2", args, code)
		}
	}
}

// A main process someone has stopped (SIGSTOP) is continued after its
// SIGTERM, as systemd's own stop does, so it can still forward and drain.
func TestStopMainContinuesAStoppedMain(t *testing.T) {
	child, got, reaped := stopChild(t, false)
	if err := child.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if code := stopMain([]string{strconv.Itoa(child.Process.Pid)}, 3*time.Second, sameCgroup); code != 0 {
		t.Fatalf("exit %d", code)
	}
	<-reaped
	if n := terms(t, got); n != 1 {
		t.Errorf("stopped child handled %d SIGTERMs, want 1 (it was never continued)", n)
	}
}
