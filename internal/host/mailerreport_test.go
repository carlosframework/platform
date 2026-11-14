package host

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The box report's MailerArmed (plan gap G6 (b)): no socket is false; a
// socket whose health answers 200 is true; a socket that accepts and never
// answers, or answers something else, is false within the timeout.
func TestBoxReportsMailerArmed(t *testing.T) {
	dir, err := os.MkdirTemp("", "mar")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	if mailerArmed(filepath.Join(dir, "absent.sock"), 200*time.Millisecond) {
		t.Fatal("no socket: armed")
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if mailerArmed(plain, 200*time.Millisecond) {
		t.Fatal("a regular file at the socket path: armed")
	}

	serve := func(name string, h http.Handler) string {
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
	ok := serve("ok.sock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	if !mailerArmed(ok, 2*time.Second) {
		t.Fatal("a healthy mailer: not armed")
	}
	sick := serve("sick.sock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	if mailerArmed(sick, 2*time.Second) {
		t.Fatal("a mailer answering 503: armed")
	}

	// A socket that accepts and never answers: what systemd's socket looks
	// like while carlos-mailer.service refuses to start.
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
	if mailerArmed(silent, 300*time.Millisecond) {
		t.Fatal("a silent socket: armed")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the health call outlived its timeout: %v", time.Since(start))
	}
}
