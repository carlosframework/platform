package mailsubmit

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func serveUnix(t *testing.T, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fwd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestSocketForwarderSends(t *testing.T) {
	var got SendRequest
	sock := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/send" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"code":"RATE"}`))
	}))
	req := SendRequest{Account: "abc", App: "docs", Host: "h", From: "a@b.c", To: []string{"x@y.z"}, Raw: []byte("raw\x00bytes")}
	status, ans, ra, err := SocketForwarder{Path: sock}.Send(context.Background(), req)
	if err != nil || status != 429 || ans.Code != CodeRate || ra != "7" {
		t.Fatalf("got %d %+v %q %v", status, ans, ra, err)
	}
	if got.Account != "abc" || got.Host != "h" || string(got.Raw) != "raw\x00bytes" {
		t.Fatalf("mailer saw %+v", got)
	}
}

func TestSocketForwarderErrors(t *testing.T) {
	ctx := context.Background()
	if _, _, _, err := (SocketForwarder{Path: "/nonexistent/m.sock"}).Send(ctx, SendRequest{}); err == nil {
		t.Fatal("dialling nothing succeeded")
	}
	// A mailer with no /v1/send (404 page) is not an answer.
	sock := serveUnix(t, http.NotFoundHandler())
	if _, _, _, err := (SocketForwarder{Path: sock}).Send(ctx, SendRequest{}); err == nil {
		t.Fatal("a 404 page read as an answer")
	}
	// A mailer that never answers is cut off at the timeout.
	slow := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(3 * time.Second) }))
	start := time.Now()
	if _, _, _, err := (SocketForwarder{Path: slow, Timeout: 200 * time.Millisecond}).Send(ctx, SendRequest{}); err == nil {
		t.Fatal("a silent mailer answered")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the timeout was not applied")
	}
}
