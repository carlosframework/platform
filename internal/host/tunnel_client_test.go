package host

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// fakeTunnelEdge accepts one registration, answers 101, then drives ONE h2
// request over the inverted conn and returns the response body it read.
func fakeTunnelEdge(t *testing.T, wantToken, wantName string) (*httptest.Server, chan string) {
	t.Helper()
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken ||
			r.Header.Get("Carlos-Tunnel-Name") != wantName {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, bufrw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
		bufrw.Flush()
		cc, err := (&http2.Transport{}).NewClientConn(conn)
		if err != nil {
			t.Errorf("h2 client: %v", err)
			return
		}
		req, _ := http.NewRequest("GET", "https://demo.example/hello", nil)
		resp, err := cc.RoundTrip(req)
		if err != nil {
			t.Errorf("roundtrip over tunnel: %v", err)
			got <- ""
			return
		}
		body, _ := io.ReadAll(resp.Body)
		got <- resp.Header.Get("X-From-Host") + ":" + string(body)
	}))
	return srv, got
}

func TestDialAndServeInvertsConnection(t *testing.T) {
	srv, got := fakeTunnelEdge(t, "sekrit", "pi-box")
	defer srv.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-From-Host", r.Host)
		fmt.Fprint(w, "pong")
	})
	conn, err := dialTunnel(srv.URL, "pi-box", "sekrit")
	if err != nil {
		t.Fatalf("dialTunnel: %v", err)
	}
	go serveTunnel(conn, handler)
	if v := <-got; v != "demo.example:pong" {
		t.Fatalf("over-tunnel response = %q, want demo.example:pong", v)
	}
}

func TestDialTunnelRejectsNon101(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	if _, err := dialTunnel(srv.URL, "pi-box", "wrong"); err == nil {
		t.Fatal("want error on 401 handshake")
	}
}

// TestTunnelLoopStateTransitions drives tunnelLoop (not dialTunnel/
// serveTunnel directly) against a fake edge that hijacks, answers 101, then
// holds the raw conn open until the test releases it — enough to observe
// tunnelState() go "" -> "connected", and then "connected" -> "reconnecting"
// once the conn is torn down. This is the state Task 6's heartbeat probe
// reads, so its transitions are worth asserting directly, not just inferring
// from dialTunnel/serveTunnel behavior.
func TestTunnelLoopStateTransitions(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, bufrw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
		bufrw.Flush()
		<-release
		conn.Close()
	}))
	defer srv.Close()

	t.Setenv("CARLOS_TUNNEL_URL", srv.URL)
	t.Setenv("CARLOS_TUNNEL_TOKEN", "sekrit")
	t.Setenv("CARLOS_TUNNEL_NAME", "pi-box")

	// tunnelLoop never returns while configured (by design — it retries
	// forever), so this goroutine outlives the test; the fake edge is torn
	// down via defer, and any further redial attempts just fail fast against
	// a closed listener.
	go tunnelLoop(http.NewServeMux())

	waitForTunnelState(t, "connected")

	close(release)

	waitForTunnelState(t, "reconnecting")
}

// TestTunnelLoopInertUnlessFullyConfigured checks the documented convention:
// tunnelLoop must return immediately — never dial, never block — unless all
// three of CARLOS_TUNNEL_URL/_TOKEN/_NAME are set.
func TestTunnelLoopInertUnlessFullyConfigured(t *testing.T) {
	cases := []struct {
		name, url, token, tname string
	}{
		{"all unset", "", "", ""},
		{"url only", "http://tunnel.invalid", "", ""},
		{"token only", "", "tok", ""},
		{"name only", "", "", "pi-box"},
		{"url and token", "http://tunnel.invalid", "tok", ""},
		{"url and name", "http://tunnel.invalid", "", "pi-box"},
		{"token and name", "", "tok", "pi-box"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CARLOS_TUNNEL_URL", c.url)
			t.Setenv("CARLOS_TUNNEL_TOKEN", c.token)
			t.Setenv("CARLOS_TUNNEL_NAME", c.tname)

			done := make(chan struct{})
			go func() {
				tunnelLoop(http.NewServeMux())
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				t.Fatal("tunnelLoop did not return promptly with an incomplete env config")
			}
		})
	}
}

func waitForTunnelState(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tunnelState() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("tunnelState() = %q, want %q before deadline", tunnelState(), want)
}
