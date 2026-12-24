package main_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease/locktest"
)

// logBuffer is a process's output, read while it writes.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The whole road, with the real binary: a console serves and copies, is
// stopped, its host is lost, and a new one gets the database back with the
// command the self-host template runs on a first boot.
func TestConsoleBackupAndRestoreBinary(t *testing.T) {
	bin := buildConsole(t)
	fx := locktest.NewLockFixture(t)
	host := func(backup string) (dir string, env []string) {
		dir = t.TempDir()
		return dir, append(os.Environ(),
			"CONSOLE_ORIGIN=http://127.0.0.1:1", "CONSOLE_ADDR=127.0.0.1:0", "CONSOLE_DB="+filepath.Join(dir, "console.db"),
			"CARLOS_REGISTRY="+filepath.Join(dir, "registry.db"),
			"CARLOS_RELEASE_PUBKEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "CARLOS_RELEASE_KEY=",
			"CARLOS_DEPLOYMENT_BUCKET="+fx.Bucket, "AWS_REGION=eu-west-1", "CONSOLE_DB_BACKUP="+backup)
	}
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("console %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	serve := func(dir string, env []string, until string) (stop func() string) {
		t.Helper()
		out := &logBuffer{}
		cmd := exec.Command(bin, "serve")
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		for end := time.Now().Add(30 * time.Second); !strings.Contains(out.String(), until); <-time.After(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %q:\n%s", until, out)
			}
		}
		return func() string {
			t.Helper()
			cmd.Process.Signal(syscall.SIGTERM)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("the console's stop: %v\n%s", err, out)
			}
			return out.String()
		}
	}

	dir, env := host("on")
	run(env, "restore", "-if-missing")
	run(env, "grant", "-operator", "paul@keymail.dev")
	stop := serve(dir, env, "database copy: copying to")
	if out, err := func() ([]byte, error) {
		cmd := exec.Command(bin, "restore")
		cmd.Env = env
		return cmd.CombinedOutput()
	}(); err == nil || !strings.Contains(string(out), "the console is running") {
		t.Errorf("restore under a serving console = %v\n%s", err, out)
	}
	run(env, "restore", "-check")
	run(env, "grant", "-operator", "kim@keymail.dev") // while it serves
	if out := stop(); !strings.Contains(out, "stopped, and up to date") {
		t.Errorf("the stop did not finish the copy:\n%s", out)
	}

	dir, env = host("on")
	if out := run(env, "restore", "-if-missing"); !strings.Contains(out, "Restored") {
		t.Errorf("the new host restored nothing:\n%s", out)
	}
	stop = serve(dir, env, "database copy: copying to")
	stop()
	// A revoke of somebody who is not an operator is refused, so these prove
	// both came back.
	run(env, "revoke", "-operator", "paul@keymail.dev")
	run(env, "revoke", "-operator", "kim@keymail.dev")

	// Switched off, a console neither copies nor asks.
	before := len(fx.Requests())
	dir, env = host("off")
	stop = serve(dir, env, "")
	<-time.After(2 * time.Second)
	out := stop()
	for _, r := range fx.Requests()[before:] {
		if strings.Contains(r, "control/console-db") {
			t.Errorf("a console with the copy off asked for %s", r)
		}
	}
	if strings.Contains(out, "database copy") {
		t.Errorf("a console with the copy off logged:\n%s", out)
	}
}
