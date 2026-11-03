package tsidentity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

func fakeWhois(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "whois.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return path
}

func TestWhoisParsesLoginNameNode(t *testing.T) {
	for _, addr := range []string{"100.64.0.1:4321", "[fd7a:115c:a1e0::1]:4321", "[::ffff:100.64.0.1]:4321"} {
		t.Run(addr, func(t *testing.T) {
			wantAddr := addr
			if addr == "[::ffff:100.64.0.1]:4321" {
				wantAddr = "100.64.0.1:4321"
			}
			path := fakeWhois(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Host != "local-tailscaled.sock" || r.URL.Path != "/localapi/v0/whois" || r.URL.Query().Get("addr") != wantAddr {
					t.Errorf("request: %s %s host=%q", r.Method, r.URL, r.Host)
				}
				fmt.Fprint(w, `{"Node":{"ComputedName":"Laptop","Tags":null},"UserProfile":{"LoginName":"Alice@github","DisplayName":"Alïce\r\n"}}`)
			})
			got, ok, err := New(path, 2*time.Second).Who(context.Background(), netip.MustParseAddrPort(addr))
			want := edge.Visitor{Login: "Alice@github", Name: "Alïce\r\n", Node: "Laptop"}
			if err != nil || !ok || got != want {
				t.Fatalf("Who = %+v, %v, %v; want %+v", got, ok, err, want)
			}
		})
	}
}

func TestWhoisTaggedNodeIsAnonymous(t *testing.T) {
	for _, body := range []string{
		`{"Node":{"ComputedName":"shop-dev","Tags":["tag:server"]},"UserProfile":{"LoginName":"alice@github"}}`,
		`{"Node":{"ComputedName":"laptop"},"UserProfile":{"LoginName":"","DisplayName":"Alice"}}`,
		`{}`, `null`,
	} {
		path := fakeWhois(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		v, ok, err := New(path, 2*time.Second).Who(context.Background(), netip.MustParseAddrPort("100.64.0.1:4321"))
		if err != nil || ok || v != (edge.Visitor{}) {
			t.Fatalf("body %s: %+v, %v, %v", body, v, ok, err)
		}
	}
}

func TestWhoisResponses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"not found", 404, "not found", false},
		{"forbidden", 403, "forbidden", true},
		{"unavailable", 503, "unavailable", true},
		{"redirect", 302, "", true},
		{"other success", 204, "", true},
		{"invalid JSON", 200, "{", true},
		{"trailing JSON", 200, `{"UserProfile":{"LoginName":"alice@github"}}{}`, true},
		{"oversized", 200, `{"UserProfile":{"LoginName":"alice@github"},"padding":"` + strings.Repeat("x", 1<<20) + `"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			path := fakeWhois(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.status == 302 {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			v, ok, err := New(path, 2*time.Second).Who(context.Background(), netip.MustParseAddrPort("100.64.0.1:4321"))
			if (err != nil) != tc.wantErr || ok || v != (edge.Visitor{}) {
				t.Fatalf("Who = %+v, %v, %v", v, ok, err)
			}
			if requests.Load() != 1 {
				t.Fatalf("requests = %d, want 1", requests.Load())
			}
		})
	}
}

func TestWhoisTimeout(t *testing.T) {
	for _, bodyStarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("body=%v", bodyStarted), func(t *testing.T) {
			path := fakeWhois(t, func(w http.ResponseWriter, r *http.Request) {
				if bodyStarted {
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			})
			start := time.Now()
			_, ok, err := New(path, 2*time.Second).Who(context.Background(), netip.MustParseAddrPort("100.64.0.1:4321"))
			elapsed := time.Since(start)
			if ok || !errors.Is(err, context.DeadlineExceeded) || elapsed < 1500*time.Millisecond || elapsed > 4*time.Second {
				t.Fatalf("Who = %v, %v after %v", ok, err, elapsed)
			}
		})
	}
}

func TestWhoisCallerContext(t *testing.T) {
	path := fakeWhois(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, ok, err := New(path, 2*time.Second).Who(ctx, netip.MustParseAddrPort("100.64.0.1:4321"))
	if ok || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("Who = %v, %v after %v", ok, err, time.Since(start))
	}
}

func TestWhoisMissingSocket(t *testing.T) {
	_, ok, err := New(filepath.Join(t.TempDir(), "absent.sock"), 2*time.Second).Who(context.Background(), netip.MustParseAddrPort("100.64.0.1:4321"))
	if ok || err == nil {
		t.Fatalf("Who = %v, %v", ok, err)
	}
}
