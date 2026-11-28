package host

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// healthServer serves h on a fresh unix socket under dir and returns its
// path; the server stops when the test ends.
func healthServer(t *testing.T, dir, name string, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(dir, name)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func healthyAt(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/health" {
		http.NotFound(w, r)
		return
	}
	w.Write([]byte(`{"ok":true}`))
}

// The box report's PusherArmed (platform push submission design §4.3, as
// MailerArmed): no socket is false; a socket whose health answers 200 is
// true; one that answers 503 (the pusher up, its configuration refused) is
// false; one that accepts and never answers is false within the timeout.
func TestBoxReportsPusherArmed(t *testing.T) {
	dir, err := os.MkdirTemp("", "par")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	if pusherArmed(filepath.Join(dir, "absent.sock"), 200*time.Millisecond) {
		t.Fatal("no socket: armed")
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if pusherArmed(plain, 200*time.Millisecond) {
		t.Fatal("a regular file at the socket path: armed")
	}
	if ok := healthServer(t, dir, "ok.sock", http.HandlerFunc(healthyAt)); !pusherArmed(ok, 2*time.Second) {
		t.Fatal("a healthy pusher: not armed")
	}
	sick := healthServer(t, dir, "sick.sock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"ok":false}`, http.StatusServiceUnavailable)
	}))
	if pusherArmed(sick, 2*time.Second) {
		t.Fatal("a pusher answering 503: armed")
	}

	// A socket that accepts and never answers: what systemd's socket looks
	// like while carlos-pusher.service refuses to start.
	silent := filepath.Join(dir, "silent.sock")
	ln, err := net.Listen("unix", silent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	start := time.Now()
	if pusherArmed(silent, 300*time.Millisecond) {
		t.Fatal("a silent socket: armed")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the health call outlived its timeout: %v", time.Since(start))
	}
}

// reportSubmission sets both armed bits, each from its own socket: the
// mailer's line moved out of agent.go unchanged, and the pusher's beside it.
func TestReportSubmissionSetsBothArmedBits(t *testing.T) {
	dir, err := os.MkdirTemp("", "rsa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	up := healthServer(t, dir, "up.sock", http.HandlerFunc(healthyAt))
	absent := filepath.Join(dir, "absent.sock")

	var p status.Probes
	reportSubmissionAt(&p, up, 2*time.Second, absent, 2*time.Second)
	if !p.MailerArmed || p.PusherArmed {
		t.Fatalf("mailer up, pusher absent: MailerArmed=%v PusherArmed=%v", p.MailerArmed, p.PusherArmed)
	}
	p = status.Probes{}
	reportSubmissionAt(&p, absent, 2*time.Second, up, 2*time.Second)
	if p.MailerArmed || !p.PusherArmed {
		t.Fatalf("mailer absent, pusher up: MailerArmed=%v PusherArmed=%v", p.MailerArmed, p.PusherArmed)
	}
}
