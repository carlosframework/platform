package host

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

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
