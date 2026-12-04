package edge

// The sender hold (hub HA spec §3.5, S3): a backhaul whose destination
// refuses before any connection is obtained waits and dials the same
// destination again inside one forward attempt, for up to backhaulHoldFor,
// then answers 503 backhaul-unreachable.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const backhaulUnreachableCopy = "This service is unavailable. Try again later."

// setBackhaulHoldFor shortens (or, with 0, turns off) the hold for one test.
func setBackhaulHoldFor(t *testing.T, d time.Duration) {
	t.Helper()
	old := backhaulHoldFor
	backhaulHoldFor = d
	t.Cleanup(func() { backhaulHoldFor = old })
}

// newHoldScene is BackhaulHolderScene with annie serving the route from an
// ordinary app (fwApp: /echo-body and the rest) and betty claiming nothing,
// so annie is the only destination and a refused dial has no alternative.
func newHoldScene(t *testing.T, addr string) *BackhaulHolderScene {
	t.Helper()
	rt := registry.Route{Host: HAForwardHost, Kind: "service", Addr: addr, Status: "ready", Account: "abc", App: "shop"}
	s := NewBackhaulHolderScene(t, t.TempDir(), nil, rt)
	s.HolderFile(t, "hosts", map[string]any{})
	return s
}

// holdDials is a destination that refuses connections while refuse says
// so (a closed loopback port, as a restarting box's would) and then
// reaches addr.
type holdDials struct {
	refused, passed atomic.Int64
	// dialed gets one value per dial, when the test asked for it.
	dialed chan struct{}
}

func (d *holdDials) total() int64 { return d.refused.Load() + d.passed.Load() }

// holdDialAt points tr at addr, refusing dial n (from 1) while refuse(n).
func holdDialAt(t *testing.T, tr *http.Transport, addr string, refuse func(n int64) bool) *holdDials {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	ln.Close()
	d := &holdDials{dialed: make(chan struct{}, 64)}
	var n atomic.Int64
	tr.CloseIdleConnections()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		select {
		case d.dialed <- struct{}{}:
		default:
		}
		target := addr
		if refuse(n.Add(1)) {
			d.refused.Add(1)
			target = closed
		} else {
			d.passed.Add(1)
		}
		var nd net.Dialer
		return nd.DialContext(ctx, network, target)
	}
	t.Cleanup(tr.CloseIdleConnections)
	return d
}

// refuseUntil refuses every dial before t.
func refuseUntil(t time.Time) func(int64) bool {
	return func(int64) bool { return time.Now().Before(t) }
}

// A destination that refuses for 1.5 s, then serves: a GET, a 10 KiB
// POST, a chunked POST and an Expect: 100-continue POST, all sent while
// it refuses, are each delivered once with the body intact.
func TestBackhaulHoldDeliversAfterRefusal(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	until := time.Now().Add(1500 * time.Millisecond)
	dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.1"), s.first.tlsAddr, refuseUntil(until))
	// A client that waits for 100 Continue before it sends the body.
	cont := s.sender.client.Transport.(*http.Transport).Clone()
	cont.ExpectContinueTimeout = 25 * time.Second
	t.Cleanup(cont.CloseIdleConnections)
	contClient := &http.Client{Transport: cont, Timeout: 30 * time.Second}

	big := bytes.Repeat([]byte("0123456789abcdef"), 640)
	cases := []struct {
		name            string
		body            []byte
		chunked, expect bool
	}{
		{"GET", nil, false, false},
		{"10 KiB POST", big, false, false},
		{"chunked POST", big, true, false},
		{"Expect: 100-continue POST", big, false, true},
	}
	type result struct {
		status  int
		body    string
		err     error
		chunked bool
	}
	results := make([]result, len(cases))
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			method, rd := http.MethodGet, io.Reader(nil)
			if c.body != nil {
				method, rd = http.MethodPost, bytes.NewReader(c.body)
				if c.chunked {
					rd = io.MultiReader(bytes.NewReader(c.body))
				}
			}
			req, err := http.NewRequest(method, "https://"+HAForwardHost+"/echo-body", rd)
			if err != nil {
				results[i].err = err
				return
			}
			client := s.sender.client
			if c.expect {
				req.Header.Set("Expect", "100-continue")
				client = contClient
			}
			resp, err := client.Do(req)
			if err != nil {
				results[i].err = err
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			// A client request with a body and no length goes chunked.
			results[i] = result{status: resp.StatusCode, body: string(b), err: err, chunked: c.body != nil && req.ContentLength == 0}
		}()
	}
	wg.Wait()
	if time.Now().Before(until) {
		t.Fatal("answered while the destination still refused")
	}
	for i, c := range cases {
		r := results[i]
		if r.err != nil || r.status != 200 || r.body != rpEcho("annie", c.body) {
			t.Errorf("%s: %d %q %v, want %q", c.name, r.status, r.body, r.err, rpEcho("annie", c.body))
		}
		if c.chunked && !r.chunked {
			t.Errorf("%s was sent with a length", c.name)
		}
	}
	if n := app.n.Load(); n != int64(len(cases)) {
		t.Fatalf("the app saw %d requests, want each once (%d)", n, len(cases))
	}
	if n := s.first.calls.Load(); n != int64(len(cases)) {
		t.Fatalf("annie's door saw %d requests, want %d", n, len(cases))
	}
	if dials.refused.Load() < int64(len(cases)) {
		t.Fatalf("%d refused dials, want every request refused before it was held", dials.refused.Load())
	}
}

// A destination that never comes back, and a client that sends the
// headers of a POST and none of its body: the 503 arrives at the hold's
// bound (plus at most one backoff step), says Connection: close and
// Retry-After: 5, and the connection closes within exitLingerBound more.
func TestBackhaulHoldStalledBodyGives503(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	setBackhaulHoldFor(t, 2*time.Second)
	failed := s.FailBackhaulDial(t, false)
	raw, err := net.DialTimeout("tcp", s.sender.tlsAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: HAForwardHost, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := c.Handshake(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fmt.Fprintf(c, "POST /echo-body HTTP/1.1\r\nHost: %s\r\nContent-Length: 1000\r\n\r\n", HAForwardHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	answered := time.Now()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "5" || !resp.Close ||
		resp.Header.Get(answerHeader) != "backhaul-unreachable" || strings.TrimSpace(string(b)) != backhaulUnreachableCopy {
		t.Fatalf("%d %v %q %v, want 503 backhaul-unreachable, Retry-After: 5, connection closing", resp.StatusCode, resp.Header, b, err)
	}
	if took := answered.Sub(start); took < backhaulHoldFor || took > backhaulHoldFor+time.Second+500*time.Millisecond {
		t.Fatalf("answered after %v, want the hold's %v plus at most one backoff step", took, backhaulHoldFor)
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("the connection stayed open while the client withheld its body: %v", err)
	}
	if waited := time.Since(answered); waited > exitLingerBound+500*time.Millisecond {
		t.Fatalf("closed %v after the answer, want about %v", waited, exitLingerBound)
	}
	if failed.Load() < 3 {
		t.Fatalf("dialled %d times, want the hold's tries", failed.Load())
	}
	if n := app.n.Load(); n != 0 {
		t.Fatalf("the app saw %d requests", n)
	}
}

// A connection that was obtained and then failed is not held: today's
// 502 at once, one dial, though there is no alternative.
func TestBackhaulHoldNotAfterConnect(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	s.sender.edge.backhaulHolds.admitted = func(string) { t.Error("a request was held after its connection was obtained") }
	failed := s.FailBackhaulAfterConnect(t)
	status, _, body := s.Request(t, "POST", "/", "once")
	if status != 502 || failed.Load() != 1 {
		t.Fatalf("after connect: %d %q dials=%d, want 502 and one dial", status, body, failed.Load())
	}
}

// stallingTLS accepts TCP and never completes a TLS handshake: the first
// connection is closed at once, every later one is held open, unanswered.
func stallingTLS(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	var mu sync.Mutex
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if accepted.Add(1) == 1 {
				conn.Close()
				continue
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	return ln.Addr().String(), &accepted
}

// A destination that accepts TCP and never completes TLS: the try still
// handshaking at the hold's deadline is aborted there, not after its own
// 5 s handshake timeout.
func TestBackhaulHoldDeadlineAbortsStalledTLS(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	setBackhaulHoldFor(t, 3*time.Second)
	addr, accepted := stallingTLS(t)
	tr := s.sender.edge.backhaulTransport("127.0.0.1")
	tr.CloseIdleConnections()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	start := time.Now()
	status, h, body := s.Request(t, "GET", "/", "")
	took := time.Since(start)
	if status != 503 || h.Get(answerHeader) != "backhaul-unreachable" || h.Get("Retry-After") != "5" {
		t.Fatalf("%d %v %q, want 503 backhaul-unreachable", status, h, body)
	}
	if took < backhaulHoldFor || took > backhaulHoldFor+time.Second+500*time.Millisecond {
		t.Fatalf("answered after %v, want %v plus at most one backoff step (a 5 s handshake timeout would be later)", took, backhaulHoldFor)
	}
	if accepted.Load() < 2 {
		t.Fatalf("accepted %d connections, want the stalled retry", accepted.Load())
	}
}

// A try that connected before the deadline is never cancelled by it: a
// destination that refuses for 1 s, then streams a 6 s answer, with a
// 3 s hold, delivers the whole answer.
func TestBackhaulHoldDeadlineDisarmedAfterConnect(t *testing.T) {
	const chunks, every = 12, 500 * time.Millisecond
	want := ""
	for i := range chunks {
		want += fmt.Sprintf("chunk %02d\n", i)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for i := range chunks {
			fmt.Fprintf(w, "chunk %02d\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-tick.C:
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(slow.Close)
	s := newHoldScene(t, slow.Listener.Addr().String())
	setBackhaulHoldFor(t, 3*time.Second)
	start := time.Now()
	dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.1"), s.first.tlsAddr, refuseUntil(start.Add(time.Second)))
	status, _, body := s.Request(t, "GET", "/", "")
	took := time.Since(start)
	if status != 200 || body != want {
		t.Fatalf("%d, %d of %d bytes after %v: want the whole stream", status, len(body), len(want), took)
	}
	if took < backhaulHoldFor+time.Second || dials.refused.Load() == 0 {
		t.Fatalf("took %v with %d refused dials; the witness needs a held request still streaming past the deadline", took, dials.refused.Load())
	}
}

// With another eligible claimant the hold does not engage: the refused
// request goes to the second box at once (TestBackhaulConnectFallback).
func TestBackhaulHoldSkippedWithAlternative(t *testing.T) {
	app := fwApp(t, "annie")
	rt := registry.Route{Host: HAForwardHost, Kind: "service", Addr: app.srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"}
	s := NewBackhaulHolderScene(t, t.TempDir(), nil, rt)
	s.sender.edge.backhaulHolds.admitted = func(string) { t.Error("held although another box serves the name") }
	failed := s.FailBackhaulDial(t, false)
	status, _, body := s.Request(t, "POST", "/echo-body", "once")
	if status != 200 || body != rpEcho("holder", []byte("once")) {
		t.Fatalf("fallback: %d %q", status, body)
	}
	if a, b := s.Counts(); a != 0 || b != 1 || failed.Load() != 1 {
		t.Fatalf("requests=%d/%d failed dials=%d, want 0/1 and 1 (no hold, no second dial)", a, b, failed.Load())
	}
}

// pathHopMarks records the replay mark each request arrived with.
type pathHopMarks struct {
	mu    sync.Mutex
	marks []string
}

func (m *pathHopMarks) add(r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.marks = append(m.marks, r.Header.Get(ReplayableHeader))
}

func (m *pathHopMarks) get() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.marks...)
}

// The hold spends no forward attempt. A held request that is then served
// arrives as attempt 1 (marked replayable) and its counter reads 1. One
// whose destination then answers with a holder is followed as attempt 2,
// and the second box's handover is relayed, not followed: two attempts.
func TestBackhaulHoldNoExtraAttempt(t *testing.T) {
	for _, follow := range []bool{false, true} {
		t.Run(fmt.Sprintf("follow=%v", follow), func(t *testing.T) {
			s := newPathHopScene(t)
			var bettyMarks, carolMarks pathHopMarks
			betty := s.box(t, "betty", "127.0.0.2", 9, func(w http.ResponseWriter, r *http.Request) {
				bettyMarks.add(r)
				if follow {
					w.Header().Set(holderHeader, "carol")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, "betty")
			})
			s.box(t, "carol", "127.0.0.3", 0, func(w http.ResponseWriter, r *http.Request) {
				carolMarks.add(r)
				w.Header().Set(HandoverHeader, FormatHandover("dora", 3))
				w.Header().Set(holderHeader, "dora")
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			s.refresh(t)
			dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.2"), betty.srv.Listener.Addr().String(), func(n int64) bool { return n <= 2 })
			r := withForwardAttempts(pathHopRequest())
			w := s.send(t, r)
			attempts := r.Context().Value(forwardAttemptsKey{}).(*atomic.Int32).Load()
			if dials.refused.Load() != 2 {
				t.Fatalf("refused dials=%d, want the request held through two", dials.refused.Load())
			}
			if got := bettyMarks.get(); len(got) != 1 || got[0] != "1" {
				t.Fatalf("betty's marks=%q, want one request, as attempt 1 (marked)", got)
			}
			if !follow {
				if w.Code != 200 || w.Body.String() != "betty" || attempts != 1 || len(carolMarks.get()) != 0 {
					t.Fatalf("%d %q attempts=%d carol=%q, want betty's answer on attempt 1", w.Code, w.Body.String(), attempts, carolMarks.get())
				}
				return
			}
			if w.Code != 503 || w.Header().Get(HandoverHeader) != "" || attempts != 2 {
				t.Fatalf("%d %v attempts=%d, want carol's 503 relayed on attempt 2", w.Code, w.Header(), attempts)
			}
			if got := carolMarks.get(); len(got) != 1 || got[0] != "" {
				t.Fatalf("carol's marks=%q, want one unmarked request (attempt 2)", got)
			}
		})
	}
}

// The caps: with backhaulHoldPerHost requests of one host held, or
// backhaulHoldPerEdge in all, the next refused request is not held: 503
// backhaul-unreachable at once, after one dial.
func TestBackhaulHoldCaps(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		host func(int) string
	}{
		{"per host", backhaulHoldPerHost, func(int) string { return HAForwardHost }},
		{"per edge", backhaulHoldPerEdge, func(i int) string { return fmt.Sprintf("h%d.example", i%32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := fwApp(t, "annie")
			s := newHoldScene(t, app.srv.Listener.Addr().String())
			e := s.sender.edge
			admitted := make(chan struct{}, tc.n+1)
			e.backhaulHolds.admitted = func(string) { admitted <- struct{}{} }
			refused := fwRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, &forwardConnectError{syscall.ECONNREFUSED}
			})
			hold := e.heldBackhaul("192.0.2.9", refused, func() bool { return false })
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			defer func() {
				cancel()
				wg.Wait()
			}()
			for i := range tc.n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://"+tc.host(i)+"/", nil)
					if resp, err := hold.RoundTrip(req); err == nil {
						resp.Body.Close()
					}
				}()
			}
			for range tc.n {
				select {
				case <-admitted:
				case <-time.After(10 * time.Second):
					t.Fatal("the requests under the cap were not all held")
				}
			}
			failed := s.FailBackhaulDial(t, false)
			status, h, body := s.Request(t, "GET", "/", "")
			if status != 503 || h.Get(answerHeader) != "backhaul-unreachable" || h.Get("Retry-After") != "5" || strings.TrimSpace(body) != backhaulUnreachableCopy {
				t.Fatalf("over the cap: %d %v %q, want 503 backhaul-unreachable", status, h, body)
			}
			if failed.Load() != 1 || len(admitted) != 0 {
				t.Fatalf("dials=%d admitted=%d, want one dial and no hold", failed.Load(), len(admitted))
			}
		})
	}
}

// A client that leaves mid-hold ends the hold within one backoff step,
// and the destination is not dialled again.
func TestBackhaulHoldCancelled(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	admitted := make(chan struct{}, 1)
	released := make(chan time.Time, 1)
	s.sender.edge.backhaulHolds.admitted = func(string) { admitted <- struct{}{} }
	s.sender.edge.backhaulHolds.released = func(string) { released <- time.Now() }
	dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.1"), s.first.tlsAddr, func(int64) bool { return true })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+HAForwardHost+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := s.sender.client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()
	for i, want := range []string{"first dial", "hold", "retry"} {
		var ch <-chan struct{} = dials.dialed
		if i == 1 {
			ch = admitted
		}
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s", want)
		}
	}
	cancel()
	cancelled := time.Now()
	select {
	case at := <-released:
		if waited := at.Sub(cancelled); waited > backhaulHoldBackoff[len(backhaulHoldBackoff)-1] {
			t.Fatalf("the hold ended %v after the client left, want within one backoff step", waited)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hold did not end when the client left")
	}
	if err := <-done; err == nil {
		t.Fatal("the cancelled request succeeded")
	}
	if n := dials.total(); n != 2 {
		t.Fatalf("dialled %d times, want no dial after the client left (2)", n)
	}
}

// Two path routes sharing one wire hostname, on different boxes, both
// refused for a while: each held request reaches its own destination.
func TestBackhaulHoldSamePathRoutes(t *testing.T) {
	s := newPathHopScene(t)
	betty := s.box(t, "betty", "127.0.0.2", 9, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "betty|"+r.Host) })
	carol := s.box(t, "carol", "127.0.0.3", 0, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "carol|"+r.Host) })
	s.refresh(t)
	until := time.Now().Add(time.Second)
	bDials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.2"), betty.srv.Listener.Addr().String(), refuseUntil(until))
	cDials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.3"), carol.srv.Listener.Addr().String(), refuseUntil(until))
	info := s.target(t)
	routes := []struct{ route, dial, box string }{
		{pathHopRoute, info.Dial, info.Box},
		{"other.example", "127.0.0.3", "carol"},
	}
	answers := make([]*httptest.ResponseRecorder, len(routes))
	var wg sync.WaitGroup
	for i, rt := range routes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = httptest.NewRecorder()
			owner := backhaulOwner{}
			if rt.route == pathHopRoute {
				owner = info.Owner
			}
			s.sender.edge.backhaulRouteTo(answers[i], pathHopRequest(), pathHopWire, rt.route, rt.dial, rt.box, owner)
		}()
	}
	wg.Wait()
	for i, want := range []string{"betty|" + pathHopWire, "carol|" + pathHopWire} {
		if w := answers[i]; w.Code != 200 || w.Body.String() != want {
			t.Errorf("route %s: %d %q, want %q", routes[i].route, w.Code, w.Body.String(), want)
		}
	}
	bHosts, _ := betty.seen()
	cHosts, _ := carol.seen()
	if len(bHosts) != 1 || len(cHosts) != 1 || bDials.refused.Load() == 0 || cDials.refused.Load() == 0 {
		t.Fatalf("betty=%v carol=%v refused=%d/%d, want one held request each", bHosts, cHosts, bDials.refused.Load(), cDials.refused.Load())
	}
}

// An upgrade held through a refusal still switches protocols: the
// response body keeps its write half through the hold's wrapper.
func TestBackhaulHoldUpgrade(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.1"), s.first.tlsAddr, func(n int64) bool { return n == 1 })
	raw, err := net.DialTimeout("tcp", s.sender.tlsAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: HAForwardHost, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", HAForwardHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	fmt.Fprint(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "annie:ping\n" {
		t.Fatalf("echo=%q %v", line, err)
	}
	if dials.refused.Load() != 1 || dials.passed.Load() != 1 {
		t.Fatalf("dials refused=%d passed=%d, want the upgrade held through one refusal", dials.refused.Load(), dials.passed.Load())
	}
}

// The hold's error wraps the last connection failure, so the connect
// branch's errors.As still finds it.
func TestBackhaulUnreachableWraps(t *testing.T) {
	var err error = &backhaulUnreachableError{&forwardConnectError{syscall.ECONNREFUSED}}
	var connect *forwardConnectError
	if !errors.As(err, &connect) || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("%v does not wrap its connection failure", err)
	}
}

// Fable I1: a GET written onto a pooled connection that the destination
// closes without answering (its edge is going down) is retried by the
// transport itself on a fresh dial, and that dial is refused. Only the
// last acquisition counts, so the hold engages and the GET is delivered
// once the destination accepts again: dial 1 made the pooled connection,
// dial 2 is refused, dial 3 (the hold's try) serves.
func TestBackhaulHoldPooledThenRefusedRedial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var conns sync.WaitGroup
	defer conns.Wait()
	go func() {
		for n := 0; ; n++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() {
				defer conns.Done()
				defer c.Close()
				br := bufio.NewReader(c)
				for i := 0; ; i++ {
					req, err := http.ReadRequest(br)
					if err != nil {
						return
					}
					io.Copy(io.Discard, req.Body)
					if n == 0 && i == 1 {
						return // closing: the second request on the first connection gets no answer
					}
					fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(req.URL.Path), req.URL.Path)
				}
			}()
		}
	}()
	refusing, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := refusing.Addr().String()
	refusing.Close()
	var dials atomic.Int64
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		target := ln.Addr().String()
		if dials.Add(1) == 2 {
			target = closed
		}
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}}
	defer tr.CloseIdleConnections()
	get := func(rt http.RoundTripper, path string) (string, error) {
		req, err := http.NewRequest(http.MethodGet, "http://shop.example.com"+path, nil)
		if err != nil {
			return "", err
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return string(b), err
	}
	// The first answer leaves its connection in the pool.
	if body, err := get(tr, "/one"); err != nil || body != "/one" {
		t.Fatalf("first request: %q %v", body, err)
	}
	e := &Edge{}
	held := make(chan string, 1)
	e.backhaulHolds.admitted = func(host string) { held <- host }
	h := e.heldBackhaul("dest", tr, func() bool { return false })
	body, err := get(h, "/two")
	if err != nil || body != "/two" {
		t.Fatalf("pooled then refused: %q %v, want the GET delivered through the hold", body, err)
	}
	select {
	case host := <-held:
		if host != "shop.example.com" {
			t.Fatalf("held %q", host)
		}
	default:
		t.Fatal("the request was not held")
	}
	if n := dials.Load(); n != 3 {
		t.Fatalf("%d dials, want 3 (pooled, refused redial, the hold's try)", n)
	}
	tr.CloseIdleConnections()
}

// Spec §3.7 for the sender hold (Fable M5), as TestWarmHoldReadsNoStore
// is for the warm-up: a request held through two refused dials and then
// delivered makes no store call while it is held. The sender's home map
// is rebuilt over a counting store, so every read it and the hold's
// alternative check (backhaulAlternative) make is counted.
func TestBackhaulHoldReadsNoStore(t *testing.T) {
	app := fwApp(t, "annie")
	s := newHoldScene(t, app.srv.Listener.Addr().String())
	store := &warmCountStore{Store: s.sender.store}
	s.sender.edge.staticStore = store
	homes := s.sender.edge.newHomeMap()
	refreshHomeMap(t, homes)
	s.sender.edge.homes.Store(homes)
	s.sender.homes = homes
	dials := holdDialAt(t, s.sender.edge.backhaulTransport("127.0.0.1"), s.first.tlsAddr, func(n int64) bool { return n <= 2 })
	var atHold, atRelease atomic.Int64
	atHold.Store(-1)
	atRelease.Store(-1)
	s.sender.edge.backhaulHolds.admitted = func(string) { atHold.Store(store.calls.Load()) }
	s.sender.edge.backhaulHolds.released = func(string) { atRelease.Store(store.calls.Load()) }
	before := store.calls.Load()
	if before == 0 {
		t.Fatal("the home map's refresh made no counted call: the counting store is not the one it reads")
	}
	status, _, body := s.Request(t, "GET", "/", "")
	if status != 200 || dials.refused.Load() != 2 {
		t.Fatalf("%d %q, %d refused dials; want 200 through the hold after 2", status, body, dials.refused.Load())
	}
	after := store.calls.Load()
	if atHold.Load() < 0 || atRelease.Load() < 0 {
		t.Fatalf("hold seams: admitted at %d, released at %d; want both called", atHold.Load(), atRelease.Load())
	}
	if atHold.Load() != atRelease.Load() || after != before {
		t.Fatalf("store calls: %d before the request, %d at the hold, %d at its release, %d after; want none", before, atHold.Load(), atRelease.Load(), after)
	}
}
