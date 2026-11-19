package activator

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

// A move cuts its host's long-lived responses at its start (region HA
// §25.4 step 2, §25.8): an SSE stream (of any encoding) or an upgraded
// connection open when the move begins no longer holds the in-flight wait
// to its bound.
// An ordinary request still does. The scene is haServiceEntry, served
// through a.ServeHTTP behind a reverse proxy with the edge's move hook,
// as the edge's tenant proxies have it (responseModifier).

// moveStreamUpstream is the app: /events is an SSE stream that sends an
// event every 20 ms until its client goes; /ws upgrades and echoes until
// either side closes; /slow answers once release is closed.
func moveStreamUpstream(t *testing.T, release <-chan struct{}) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			f := w.(http.Flusher)
			for i := 0; ; i++ {
				// Two writes per event, so a boundary is never a read's
				// edge by accident.
				fmt.Fprintf(w, "id: %d\n", i)
				f.Flush()
				fmt.Fprintf(w, "data: tick %d\n\n", i)
				f.Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		case "/gzevents":
			// A compressed SSE stream, negotiated by the client's own
			// Accept-Encoding (which the proxy passes on), flushed per event.
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				t.Error("the client's Accept-Encoding did not reach the app")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			gz := gzip.NewWriter(w)
			f := w.(http.Flusher)
			for i := 0; ; i++ {
				fmt.Fprintf(gz, "id: %d\ndata: tick %d\n\n", i, i)
				gz.Flush()
				f.Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		case "/ws":
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n")
			brw.Flush()
			io.Copy(conn, brw)
		case "/slow":
			select {
			case <-release:
			case <-r.Context().Done():
			}
			io.WriteString(w, "done")
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

// moveStreamFront serves s's host through a.ServeHTTP and a reverse
// proxy to up whose response hook is the edge's.
func moveStreamFront(t *testing.T, s *haSvc, up *url.URL) string {
	t.Helper()
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(pr *httputil.ProxyRequest) { pr.SetURL(up) },
		ModifyResponse: func(resp *http.Response) error { edge.MarkMoveStream(resp); return nil },
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.a.ServeHTTP(w, r, s.rt, proxy)
	}))
	t.Cleanup(front.Close)
	return front.URL
}

func (s *haSvc) inflight() int {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if e := s.a.entries[s.rt.Host]; e != nil {
		return e.inflight
	}
	return 0
}

// openEvents opens the SSE stream and reads its first two events.
func openEvents(t *testing.T, front string) (*http.Response, *bufio.Reader) {
	t.Helper()
	resp, err := http.Get(front + "/events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	br := bufio.NewReader(resp.Body)
	for seen := 0; seen < 2; {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
		if line == "\n" {
			seen++
		}
	}
	return resp, br
}

// moveAndWait begins the move, ends its streams and waits for the host's
// requests here as the drain does, with the drain's 10 s bound. It
// answers how long the wait took and its error.
func moveAndWait(t *testing.T, s *haSvc, bound time.Duration) (time.Duration, error) {
	t.Helper()
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	s.a.EndMoveStreams(s.rt.Host)
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	err := s.a.WaitDrainInflight(ctx, s.rt.Host)
	return time.Since(start), err
}

func TestMoveEndsAnSSEStreamAtItsStart(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	front := moveStreamFront(t, s, moveStreamUpstream(t, nil))
	_, br := openEvents(t, front)
	if n := s.inflight(); n != 1 {
		t.Fatalf("in flight = %d with the stream open, want 1", n)
	}
	took, err := moveAndWait(t, s, 10*time.Second)
	if err != nil || took > time.Second {
		t.Fatalf("the in-flight wait took %v (%v): an open SSE stream held the move", took, err)
	}
	// The stream is cut: the client's read ends, and it reconnects.
	wantStreamEnded(t, br)
	if n := s.inflight(); n != 0 {
		t.Fatalf("in flight = %d after the end", n)
	}
}

// A stream that opens after the move's start (its request admitted before
// it, on a ticket) is cut as soon as its head says it is one.
func TestMoveEndsAStreamThatOpensAfterItsStart(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	front := moveStreamFront(t, s, moveStreamUpstream(t, nil))
	if _, err := moveAndWait(t, s, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(front + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	wantStreamEnded(t, resp.Body)
}

// wantStreamEnded waits for r to end, by EOF or by an error: a cut stream
// ends either way.
func wantStreamEnded(t *testing.T, r io.Reader) {
	t.Helper()
	done := make(chan struct{})
	goTracked(func() { io.Copy(io.Discard, r); close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream was not cut")
	}
}

// A compressed SSE stream, which the client asked for, is cut the same
// way, and the drain does not wait out the bound.
func TestMoveClosesAnEncodedSSEStream(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	front := moveStreamFront(t, s, moveStreamUpstream(t, nil))
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	req, _ := http.NewRequest(http.MethodGet, front+"/gzevents", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding %q", resp.Header.Get("Content-Encoding"))
	}
	// The client decodes two events before the move.
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(zr)
	for seen := 0; seen < 2; {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the stream: %v", err)
		}
		if line == "\n" {
			seen++
		}
	}
	took, err := moveAndWait(t, s, 10*time.Second)
	if err != nil || took > time.Second {
		t.Fatalf("the in-flight wait took %v (%v): an encoded SSE stream held the move", took, err)
	}
	wantStreamEnded(t, br)
}

func TestMoveEndsAnUpgradedConnectionAtItsStart(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	front := moveStreamFront(t, s, moveStreamUpstream(t, nil))
	conn, err := net.Dial("tcp", strings.TrimPrefix(front, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: shop.example.com\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	io.WriteString(conn, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	if n := s.inflight(); n != 1 {
		t.Fatalf("in flight = %d with the connection open, want 1", n)
	}
	took, err := moveAndWait(t, s, 10*time.Second)
	if err != nil || took > time.Second {
		t.Fatalf("the in-flight wait took %v (%v): an upgraded connection held the move", took, err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection is still open: %v", err)
	}
}

// An ordinary request is not ended: it holds the in-flight wait to its
// bound, as before.
func TestMoveKeepsTheBoundForAnOrdinaryRequest(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	release := make(chan struct{})
	front := moveStreamFront(t, s, moveStreamUpstream(t, release))
	got := make(chan string, 1)
	goTracked(func() {
		resp, err := http.Get(front + "/slow")
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- string(b)
	})
	waitUntil(t, "the request in flight", func() bool { return s.inflight() == 1 })
	took, err := moveAndWait(t, s, 300*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || took < 300*time.Millisecond {
		t.Fatalf("the wait ended after %v (%v): an ordinary request was cut short", took, err)
	}
	close(release)
	if b := <-got; b != "done" {
		t.Fatalf("the ordinary request answered %q", b)
	}
}
