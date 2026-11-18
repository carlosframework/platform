package tunnelclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// TestLoopDrain (#511 R24): once Drain closes, the box's tunnel refuses
// new streams before its handler sees them, lets the stream it accepted
// before the drain finish, and then Loop returns by itself without
// dialing again. A drain closed before Loop starts dials nothing.
func TestLoopDrain(t *testing.T) {
	var registrations atomic.Int32
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	conns := make(chan *http2.ClientConn, 4)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registrations.Add(1)
		conn, bufrw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
		bufrw.Flush()
		//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
		cc, err := (&http2.Transport{}).NewClientConn(conn)
		if err != nil {
			t.Errorf("h2 client: %v", err)
			return
		}
		conns <- cc
	}))
	defer edge.Close()

	var seen sync.Map
	accepted := make(chan struct{})
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.URL.Path, true)
		if r.URL.Path == "/accepted" {
			close(accepted)
			<-release
		}
		io.WriteString(w, "ok")
	})
	drain := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		Loop(context.Background(), Config{URL: edge.URL, Name: "pi/box-1", Token: "t", Handler: handler, Drain: drain, Logf: t.Logf})
	}()
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	var cc *http2.ClientConn
	select {
	case cc = <-conns:
	case <-time.After(5 * time.Second):
		t.Fatal("the box never connected")
	}
	result := make(chan string, 1)
	go func() {
		req, _ := http.NewRequest("POST", "https://shop.example.com/accepted", nil)
		resp, err := cc.RoundTrip(req)
		if err != nil {
			result <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		result <- string(b)
	}()
	<-accepted

	close(drain)
	deadline := time.Now().Add(5 * time.Second)
	for !cc.State().Closing {
		if time.Now().After(deadline) {
			t.Fatal("the box's GOAWAY never reached the hub side")
		}
		time.Sleep(time.Millisecond)
	}
	req, _ := http.NewRequest("POST", "https://shop.example.com/after-drain", nil)
	if _, err := cc.RoundTrip(req); err == nil {
		t.Fatal("a draining box took a new stream")
	}
	if _, ok := seen.Load("/after-drain"); ok {
		t.Fatal("a stream opened after the drain reached the handler")
	}
	close(release)
	if got := <-result; got != "ok" {
		t.Fatalf("the stream accepted before the drain: %q", got)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a drained Loop did not return once its connection ended")
	}
	// TestLoopDrain
	if n := registrations.Load(); n != 1 {
		t.Fatalf("a drained Loop dialed again: %d registrations", n)
	}

	// Drained before it starts: no dial at all.
	early := make(chan struct{})
	close(early)
	Loop(context.Background(), Config{URL: edge.URL, Name: "pi/box-1", Token: "t", Handler: handler, Drain: early, Logf: t.Logf})
	if n := registrations.Load(); n != 1 {
		t.Fatalf("a Loop drained before it started dialed: %d registrations", n)
	}
}
