package pusher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// shortSockDir is a directory short enough for a unix socket path.
func shortSockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "psh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serveOn starts Serve on a fresh unix socket with peer and handler, and
// returns the socket path and the log lines.
func serveOn(t *testing.T, peer func(net.Conn) error, h http.Handler) (string, *logLines) {
	t.Helper()
	sock := filepath.Join(shortSockDir(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logLines{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, Config{Listener: ln, PeerOK: peer, Handler: h, Logf: logs.add}) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return sock, logs
}

// logLines collects formatted log lines, safe for the server's goroutines.
type logLines struct {
	mu    sync.Mutex
	lines []string
	n     atomic.Int32
}

func (l *logLines) add(format string, args ...any) {
	l.n.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func sockClient(sock string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

// countingHandler is NewHandler(nil, nil) that counts the requests it saw.
func countingHandler(n *atomic.Int32) http.Handler {
	inner := NewHandler(nil, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		inner.ServeHTTP(w, r)
	})
}

// rawExchange dials sock, writes a whole request, and reads until EOF. A
// refused peer reads EOF (or a reset) with no byte of an answer.
func rawExchange(t *testing.T, sock string) string {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET /v1/health HTTP/1.1\r\nHost: pusher\r\nConnection: close\r\n\r\n")
	b, err := io.ReadAll(c)
	if err != nil && !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("read: %v", err)
	}
	return string(b)
}

// A peer the rule refuses is closed at accept: it reads nothing, the
// handler never runs, and the refusal is logged.
func TestPusherServeRefusesBeforeReading(t *testing.T) {
	var seen atomic.Int32
	sock, logs := serveOn(t, func(net.Conn) error { return errors.New("not the agent") }, countingHandler(&seen))
	if got := rawExchange(t, sock); got != "" {
		t.Fatalf("a refused peer read %q", got)
	}
	if seen.Load() != 0 {
		t.Fatal("the handler ran for a refused peer")
	}
	if logs.n.Load() == 0 {
		t.Fatal("the refusal was not logged")
	}
}

// No peer rule admits nobody.
func TestPusherServeWithNoPeerRuleRefusesAll(t *testing.T) {
	var seen atomic.Int32
	sock, _ := serveOn(t, nil, countingHandler(&seen))
	if got := rawExchange(t, sock); got != "" || seen.Load() != 0 {
		t.Fatalf("a nil peer rule admitted a peer: %q", got)
	}
}

// Refusals are logged at most once a second, with the suppressed count on
// the next line.
func TestPusherRefusalLogIsRateLimited(t *testing.T) {
	var lines []string
	clock := time.Unix(1_700_000_000, 0)
	v := &vettedListener{logf: func(f string, a ...any) { lines = append(lines, f) }, now: func() time.Time { return clock }}
	for range 5 {
		v.logRefusal(errors.New("x"))
	}
	clock = clock.Add(1100 * time.Millisecond)
	v.logRefusal(errors.New("x"))
	if len(lines) != 2 || !strings.Contains(lines[1], "suppressed") {
		t.Fatalf("log lines %q", lines)
	}
}

// GET /v1/health is 200 {"ok":true} while healthy reports nil, and 503
// {"ok":false} while it reports an error (the box reports not armed).
// POST /v1/send is not served until a send handler is given (Task 3).
func TestPusherHealth(t *testing.T) {
	var sick atomic.Bool
	healthy := func() error {
		if sick.Load() {
			return errors.New("configuration refused")
		}
		return nil
	}
	sock, _ := serveOn(t, func(net.Conn) error { return nil }, NewHandler(nil, healthy))
	get := func() (int, string) {
		t.Helper()
		resp, err := sockClient(sock).Get("http://pusher/v1/health")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if code, body := get(); code != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("healthy: health = %d %q", code, body)
	}
	sick.Store(true)
	if code, body := get(); code != http.StatusServiceUnavailable || body != `{"ok":false}` {
		t.Fatalf("unhealthy: health = %d %q", code, body)
	}
	r2, err := sockClient(sock).Post("http://pusher/v1/send", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /v1/send with no send handler = %d, want 404", r2.StatusCode)
	}
}

// With no health function at all the pusher is not healthy: a server that
// was never told whether its configuration loaded must not report armed.
func TestPusherHealthWithoutCheckIsUnhealthy(t *testing.T) {
	sock, _ := serveOn(t, func(net.Conn) error { return nil }, NewHandler(nil, nil))
	resp, err := sockClient(sock).Get("http://pusher/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("health with no check = %d, want 503", resp.StatusCode)
	}
}

func TestActivatedListenerRefusesWithoutSystemdSocket(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if _, err := ActivatedListener(env(nil), 42); err == nil {
		t.Fatal("no LISTEN_PID: accepted")
	}
	if _, err := ActivatedListener(env(map[string]string{"LISTEN_PID": "41", "LISTEN_FDS": "1"}), 42); err == nil {
		t.Fatal("another process's LISTEN_PID: accepted")
	}
	if _, err := ActivatedListener(env(map[string]string{"LISTEN_PID": "42", "LISTEN_FDS": "2"}), 42); err == nil {
		t.Fatal("LISTEN_FDS=2: accepted")
	}
}
