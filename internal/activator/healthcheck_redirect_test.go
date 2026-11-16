package activator

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// forceSSLApp answers the way a Rails app with config.force_ssl does: a 301
// to https for any request that does not say it arrived over TLS. A request
// that follows that redirect is a TLS handshake on a plain listener, which
// the server sees as a malformed request and the client as a failed probe
// (discussion #845). It counts every request that said https.
func forceSSLApp(t *testing.T, ln net.Listener) *atomic.Int32 {
	t.Helper()
	var https atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-Proto") != "https" {
			http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
			return
		}
		https.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return &https
}

// redirectingApp redirects every request to https, whatever it says.
func redirectingApp(t *testing.T, ln net.Listener) {
	t.Helper()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+r.Host+"/", http.StatusMovedPermanently)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A force_ssl app on its unix socket becomes healthy: the probe says it
// came over https, as the edge does on a real request, so the app takes its
// normal path (#845).
func TestWaitHealthySaysHTTPS(t *testing.T) {
	requireUnixSockets(t)
	sock := tmpSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	https := forceSSLApp(t, ln)
	if err := waitHealthyCtx(context.Background(), sock, 2*time.Second); err != nil {
		t.Fatalf("waitHealthy: %v", err)
	}
	if https.Load() == 0 {
		t.Fatal("the probe never said https")
	}
}

// A redirect is an answer under 500, so it is healthy. Following it would
// start TLS on a plain socket and fail every probe until the deadline (#845).
func TestWaitHealthyDoesNotFollowRedirects(t *testing.T) {
	requireUnixSockets(t)
	sock := tmpSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	redirectingApp(t, ln)
	if err := waitHealthyCtx(context.Background(), sock, 2*time.Second); err != nil {
		t.Fatalf("waitHealthy on a redirecting app: %v", err)
	}
}

// The TCP probe behaves the same way.
func TestWaitHealthyAddrSaysHTTPSAndDoesNotFollowRedirects(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	https := forceSSLApp(t, ln)
	if err := waitHealthyAddrCtx(context.Background(), ln.Addr().String(), 2*time.Second); err != nil {
		t.Fatalf("waitHealthyAddr: %v", err)
	}
	if https.Load() == 0 {
		t.Fatal("the probe never said https")
	}

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	redirectingApp(t, ln2)
	if err := waitHealthyAddrCtx(context.Background(), ln2.Addr().String(), 2*time.Second); err != nil {
		t.Fatalf("waitHealthyAddr on a redirecting app: %v", err)
	}
}

// A 500 is still unhealthy, and the error names the status rather than a
// redirect target.
func TestWaitHealthyStillFailsA500(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	err = waitHealthyAddrCtx(context.Background(), ln.Addr().String(), 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("waitHealthyAddr on a 500 = %v, want HTTP 500", err)
	}
}
