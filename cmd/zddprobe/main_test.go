package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("ZDDPROBE_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// launch starts this test binary as the probe with argv, as the platform
// starts an instance: argv only, no shell. It returns the command and a
// reader on the probe's stdout.
func launch(t *testing.T, env []string, argv ...string) (*exec.Cmd, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Env = append(append(os.Environ(), "ZDDPROBE_AS_MAIN=1"), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return cmd, bufio.NewReader(out)
}

func unixClient(sock string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
}

// getOverUnix retries until the socket answers, with a 10 s cap, and returns
// the body.
func getOverUnix(t *testing.T, sock, path string) string {
	t.Helper()
	c := unixClient(sock)
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := c.Get("http://probe" + path)
		if err == nil {
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe never answered on %s: %v", sock, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestProbeServesWithThePlatformsRunArgv(t *testing.T) {
	dir := t.TempDir()
	sock, db := filepath.Join(dir, "app.sock"), filepath.Join(dir, "app.db")
	cmd, stdout := launch(t, []string{"ZDDPROBE_TRACE=1"}, "--socket", sock, "--db", db) // backend_exec.go:2335
	if body := getOverUnix(t, sock, "/healthz"); !strings.HasPrefix(body, "ok ") {
		t.Fatalf("body %q", body)
	}
	if line, err := stdout.ReadString('\n'); err != nil || line != "serving\n" {
		t.Fatalf("trace line %q, %v", line, err)
	}

	// SIGTERM drains: a request inside the handler still completes, then exit 0.
	type result struct {
		status int
		body   string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := unixClient(sock).Get("http://probe/inflight")
		if err != nil {
			done <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		done <- result{resp.StatusCode, string(b), err}
	}()
	if line, err := stdout.ReadString('\n'); err != nil || line != "serving\n" {
		t.Fatalf("trace line %q, %v", line, err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.status != 200 || !strings.HasPrefix(r.body, "ok ") {
		t.Fatalf("in-flight request: %d %q %v", r.status, r.body, r.err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit after SIGTERM: %v", err)
	}
}

func TestProbeServesWithVetsArgv(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "app.sock")
	launch(t, nil, "-socket", sock) // internal/vet/vet.go:135
	if body := getOverUnix(t, sock, "/"); !strings.HasPrefix(body, "ok ") {
		t.Fatalf("body %q", body)
	}
}

func TestProbeIsSilentWithoutTrace(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "app.sock")
	cmd, stdout := launch(t, []string{"ZDDPROBE_TRACE="}, "--socket", sock)
	getOverUnix(t, sock, "/")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(stdout)
	if len(rest) != 0 {
		t.Fatalf("stdout %q without ZDDPROBE_TRACE", rest)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit after SIGTERM: %v", err)
	}
}

func TestProbeRequiresSocket(t *testing.T) {
	cmd, _ := launch(t, nil, "--db", "x.db")
	if err := cmd.Wait(); err == nil {
		t.Fatal("probe without --socket exited 0")
	}
}
