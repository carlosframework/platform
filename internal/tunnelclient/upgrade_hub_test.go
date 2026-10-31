package tunnelclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The hub half of an upgrade (#471 spec §4.3 steps 5 and 9, §8.1 cases 1
// to 5), over the same in-memory pair as the box tests: the box side is
// Task 1's ServeWith over Mark of a test handler that plays the box edge's
// reverse proxy (hijack, write the app's 101 in-band, splice).

const (
	wsKey    = "dGhlIHNhbXBsZSBub25jZQ=="
	wsAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	wsProto  = "actioncable-v1-json"
	the101   = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + wsAccept + "\r\nSec-WebSocket-Protocol: " + wsProto + "\r\n\r\n"
)

// upgradeRequest is the request as the hub's reverse proxy hands it to the
// transport: HTTP/1.1 upgrade headers intact.
func upgradeRequest(tok string) *http.Request {
	req, _ := http.NewRequest("GET", "https://shop.example.com/cable", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", tok)
	req.Header.Set("Sec-WebSocket-Key", wsKey)
	req.Header.Set("Sec-WebSocket-Version", "13")
	return req
}

// boxEnd is one box handler's view of the test: what it saw, when its
// Hijack returned the conn, and when it returned.
type boxEnd struct {
	req      chan *http.Request
	hijacked chan struct{}
	done     chan struct{}
}

// hijackingBox is the box's edge as the shim sees it: it hijacks the
// stream and hands the conn to play. Each request gets its own boxEnd
// from ends, so a fixture serves several requests in order.
func hijackingBox(t *testing.T, ends <-chan *boxEnd, play func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter)) http.Handler {
	return Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e := <-ends
		defer close(e.done)
		e.req <- r
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("the shim's writer is not a Hijacker on an upgrade")
			return
		}
		conn, brw, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		close(e.hijacked)
		defer conn.Close()
		play(r, conn, brw)
	}))
}

func newBoxEnd(ends chan<- *boxEnd) *boxEnd {
	e := &boxEnd{req: make(chan *http.Request, 1), hijacked: make(chan struct{}), done: make(chan struct{})}
	ends <- e
	return e
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

// writeIn writes s in-band and flushes, as the box proxy's res.Write(brw).
func writeIn(brw *bufio.ReadWriter, s string) {
	brw.WriteString(s)
	brw.Flush()
}

func TestRoundTripUpgradeReturnsThe101(t *testing.T) {
	ends := make(chan *boxEnd, 1)
	cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
		if r.Header.Get("Sec-WebSocket-Key") != wsKey {
			writeIn(brw, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
			return
		}
		// The app's first frame goes out in the same flush as its 101 (an
		// Action Cable welcome does): it must reach the hub after the 101,
		// from the bytes the handshake read had already buffered.
		writeIn(brw, the101+"welcome")
		io.Copy(io.Discard, conn)
	}))
	e := newBoxEnd(ends)
	req := upgradeRequest("websocket")
	resp, err := RoundTripUpgrade(context.Background(), cc, req)
	if err != nil {
		t.Fatalf("RoundTripUpgrade: %v", err)
	}
	r := <-e.req
	if r.Header.Get("Connection") != "Upgrade" || r.Header.Get("Upgrade") != "websocket" {
		t.Errorf("box saw Connection %q, Upgrade %q", r.Header.Get("Connection"), r.Header.Get("Upgrade"))
	}
	if req.Header.Get("Connection") != "Upgrade" || req.Header.Get("Upgrade") != "websocket" || req.Header.Get(UpgradeHeader) != "" {
		t.Errorf("the caller's request was changed: %v", req.Header)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols ||
		resp.Header.Get("Upgrade") != "websocket" ||
		resp.Header.Get("Sec-WebSocket-Accept") != wsAccept ||
		resp.Header.Get("Sec-WebSocket-Protocol") != wsProto {
		t.Fatalf("got %d %v, want the app's 101", resp.StatusCode, resp.Header)
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatalf("body %T is not an io.ReadWriteCloser", resp.Body)
	}
	if _, ok := resp.Body.(*UpgradeConn); !ok {
		t.Fatalf("body %T is not an *UpgradeConn", resp.Body)
	}
	first := make([]byte, len("welcome"))
	readc := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(rwc, first)
		readc <- err
	}()
	select {
	case err := <-readc:
		if err != nil || string(first) != "welcome" {
			t.Fatalf("first bytes after the 101 = %q, %v", first, err)
		}
	case <-time.After(5 * time.Second):
		rwc.Close()
		<-readc
		t.Fatal("the bytes that came with the 101 never reached the hub's reader")
	}
	if err := rwc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	waitDone(t, e.done, "the box handler")
}

func TestUpgradeCarriesBytesVerbatim(t *testing.T) {
	const size = 1 << 20
	var got bytes.Buffer // what the box received; read after its handler returns
	ends := make(chan *boxEnd, 1)
	cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
		writeIn(brw, the101)
		io.Copy(conn, io.TeeReader(conn, &got)) // echo until the hub's half-close
	}))
	e := newBoxEnd(ends)
	resp, err := RoundTripUpgrade(context.Background(), cc, upgradeRequest("websocket"))
	if err != nil {
		t.Fatalf("RoundTripUpgrade: %v", err)
	}
	uc := resp.Body.(*UpgradeConn)
	defer uc.Close()

	sent := make([]byte, size)
	rand.Read(sent)
	werr := make(chan error, 1)
	go func() {
		_, err := uc.Write(sent)
		werr <- err
	}()
	back := make([]byte, size)
	if _, err := io.ReadFull(uc, back); err != nil {
		t.Fatalf("read the echo: %v", err)
	}
	if err := <-werr; err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := uc.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	waitDone(t, e.done, "the box handler")
	if rest, err := io.ReadAll(uc); err != nil || len(rest) != 0 {
		t.Fatalf("after the box returned: %d bytes, %v; want a clean end", len(rest), err)
	}
	if !bytes.Equal(got.Bytes(), sent) {
		t.Fatalf("hub to box: the box received %d bytes that differ from the %d sent", got.Len(), size)
	}
	if !bytes.Equal(back, sent) {
		t.Fatalf("box to hub: the hub received bytes that differ from the box's echo")
	}
}

func TestRoundTripUpgradePassesRefusalsThrough(t *testing.T) {
	saw := make(chan *http.Request, 1)
	cc := h2Pair(t, Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw <- r
		w.Header().Set("Location", "/.carlos/gate")
		w.WriteHeader(http.StatusFound)
		io.WriteString(w, "gate body")
	})))
	resp, err := RoundTripUpgrade(context.Background(), cc, upgradeRequest("websocket"))
	if err != nil {
		t.Fatalf("RoundTripUpgrade: %v, want the box's 302", err)
	}
	defer resp.Body.Close()
	if r := <-saw; r.Header.Get("Upgrade") != "websocket" {
		t.Fatalf("the box did not see an upgrade: %v", r.Header)
	}
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/.carlos/gate" {
		t.Fatalf("got %d %v, want the 302", resp.StatusCode, resp.Header)
	}
	if _, ok := resp.Body.(*UpgradeConn); ok {
		t.Fatal("a refusal's body is an UpgradeConn")
	}
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "gate body" {
		t.Fatalf("body = %q, %v", b, err)
	}
}

// The marker counts only on a 200 (#471 Task 2 review, carried to Task 3):
// a box that marks any other status is not running the shim's contract, and
// its answer goes through as an ordinary refusal. The handler is raw, not
// Mark's, since the shim never marks anything but its hijack's 200. The
// control on the same pair is a raw marked 200 with an in-band 101, which
// is honoured.
func TestRoundTripUpgradeHonoursTheMarkerOnlyOnA200(t *testing.T) {
	cc := h2Pair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(UpgradedHeader, "1")
		if r.URL.Path == "/refused" {
			w.Header().Set("Location", "/.carlos/gate")
			w.WriteHeader(http.StatusFound)
			io.WriteString(w, "gate body")
			return
		}
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, switching)
		w.(http.Flusher).Flush()
		io.Copy(io.Discard, r.Body)
	}))

	req := upgradeRequest("websocket")
	req.URL.Path = "/refused"
	resp, err := RoundTripUpgrade(context.Background(), cc, req)
	if err != nil {
		t.Fatalf("marked 302: %v, want the 302 as a refusal", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/.carlos/gate" {
		t.Fatalf("marked 302: got %d %v, want the box's 302", resp.StatusCode, resp.Header)
	}
	if _, ok := resp.Body.(*UpgradeConn); ok {
		t.Fatal("a marked 302's body is an UpgradeConn")
	}
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "gate body" {
		t.Fatalf("marked 302: body = %q, %v", b, err)
	}

	// Control: a raw marked 200 is the hijack's answer.
	resp, err = RoundTripUpgrade(context.Background(), cc, upgradeRequest("websocket"))
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("control: %v, %v; want the in-band 101", resp, err)
	}
	if _, ok := resp.Body.(*UpgradeConn); !ok {
		t.Fatalf("control: body %T, want an UpgradeConn", resp.Body)
	}
	resp.Body.Close()
}

// boxReadErr is what the box handler's first conn Read returned.
func boxReadErr(conn net.Conn, out chan<- error) {
	_, err := conn.Read(make([]byte, 1))
	out <- err
}

// wantReset waits for the box handler's Read to fail with a stream reset:
// not io.EOF, which is the hub's clean half-close.
func wantReset(t *testing.T, readErr <-chan error, done <-chan struct{}) {
	t.Helper()
	select {
	case err := <-readErr:
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("box conn Read = %v, want the stream's reset", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the box conn's Read did not fail within 1 s: the stream was not reset")
	}
	waitDone(t, done, "the box handler")
}

func TestRoundTripUpgradeRefusesBadInBand101(t *testing.T) {
	old := upgradeHandshakeTimeout
	upgradeHandshakeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { upgradeHandshakeTimeout = old })

	cases := []struct {
		name    string
		inBand  string // written after the hijack; "" writes nothing
		wantErr bool
	}{
		{"control: a well-formed 101", the101, false},
		{"65 KiB of headers", "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nX-Pad: " +
			strings.Repeat("a", 65<<10) + "\r\n\r\n", true},
		{"nothing within the deadline", "", true},
		{"not a 101", "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n", true},
		{"another protocol", "HTTP/1.1 101 Switching Protocols\r\nUpgrade: h2c\r\nConnection: Upgrade\r\n\r\n", true},
		{"not HTTP", "SSH-2.0-OpenSSH\r\n\r\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A pair per case, so one case's stream cannot meet another's box.
			readErr := make(chan error, 1)
			ends := make(chan *boxEnd, 1)
			cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
				if c.inBand != "" {
					writeIn(brw, c.inBand) // may fail once the hub has reset: the Read below reports it
				}
				boxReadErr(conn, readErr)
			}))
			e := newBoxEnd(ends)
			type result struct {
				resp *http.Response
				err  error
			}
			res := make(chan result, 1)
			go func() {
				resp, err := RoundTripUpgrade(context.Background(), cc, upgradeRequest("websocket"))
				res <- result{resp, err}
			}()
			var got result
			select {
			case got = <-res:
			case <-time.After(5 * time.Second):
				t.Fatal("RoundTripUpgrade did not return within 5 s (the test deadline is 200 ms)")
			}
			select {
			case <-e.req:
			case <-time.After(5 * time.Second):
				t.Fatalf("the box never saw the stream (%v)", got.err)
			}
			if !c.wantErr {
				if got.err != nil || got.resp.StatusCode != http.StatusSwitchingProtocols {
					t.Fatalf("control: %v, %v; want the 101", got.resp, got.err)
				}
				got.resp.Body.Close()
				wantReset(t, readErr, e.done)
				return
			}
			if !errors.Is(got.err, ErrUpgradeHandshake) {
				t.Fatalf("err = %v, want ErrUpgradeHandshake", got.err)
			}
			if got.resp != nil {
				t.Fatalf("a response came back with the error: %d", got.resp.StatusCode)
			}
			wantReset(t, readErr, e.done)
		})
	}
}

func TestRoundTripUpgradeRefusesBadTokens(t *testing.T) {
	var streams atomic.Int32 // every stream the box serves, before the shim
	ends := make(chan *boxEnd, 1)
	box := hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
		writeIn(brw, the101)
		io.Copy(io.Discard, conn)
	})
	cc := h2Pair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streams.Add(1)
		box.ServeHTTP(w, r)
	}))
	for _, tok := range []string{"web socket", strings.Repeat("a", MaxUpgradeTokenLen+1)} {
		resp, err := RoundTripUpgrade(context.Background(), cc, upgradeRequest(tok))
		if !errors.Is(err, ErrUpgradeHandshake) || resp != nil {
			t.Fatalf("token %q: %v, %v; want ErrUpgradeHandshake", tok, resp, err)
		}
	}
	if n := streams.Load(); n != 0 {
		t.Fatalf("the box served %d streams for refused tokens, want 0", n)
	}
	// Control: the same fixture serves a valid token.
	e := newBoxEnd(ends)
	resp, err := RoundTripUpgrade(context.Background(), cc, upgradeRequest("websocket"))
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	<-e.req
	resp.Body.Close()
	waitDone(t, e.done, "the box handler")
	if n := streams.Load(); n != 1 {
		t.Fatalf("control: the box served %d streams, want 1", n)
	}
}

func TestUpgradeConnCloseResetsBothWays(t *testing.T) {
	// upgraded opens one socket through a fresh pair whose box runs play.
	upgraded := func(t *testing.T, ctx context.Context, play func(conn net.Conn)) (*UpgradeConn, *boxEnd) {
		t.Helper()
		ends := make(chan *boxEnd, 1)
		cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
			writeIn(brw, the101)
			play(conn)
		}))
		e := newBoxEnd(ends)
		resp, err := RoundTripUpgrade(ctx, cc, upgradeRequest("websocket"))
		if err != nil {
			t.Fatalf("RoundTripUpgrade: %v", err)
		}
		<-e.req
		return resp.Body.(*UpgradeConn), e
	}

	t.Run("Close resets the stream", func(t *testing.T) {
		readErr := make(chan error, 1)
		uc, e := upgraded(t, context.Background(), func(conn net.Conn) { boxReadErr(conn, readErr) })
		if err := uc.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		wantReset(t, readErr, e.done)
		if err := uc.Close(); err != nil {
			t.Fatalf("second close: %v", err)
		}
		if _, err := uc.Write([]byte("x")); err == nil {
			t.Fatal("Write after Close succeeded")
		}
		if _, err := uc.Read(make([]byte, 1)); err == nil {
			t.Fatal("Read after Close succeeded")
		}
	})

	// Task 1's carry: a box Write blocked on the hub's flow control holds
	// the box handler open (its fence waits for the Write) until the hub
	// resets the stream. The hub never reads, and x/net's client stream
	// window is 4 MiB, so a 5 MiB Write cannot complete; hookWrite says the
	// Write is inside its guarded section.
	t.Run("Close ends a box Write blocked on flow control", func(t *testing.T) {
		inWrite := make(chan struct{})
		writeErr := make(chan error, 1)
		uc, e := upgraded(t, context.Background(), func(conn net.Conn) {
			uc := conn.(*upgradedConn)
			var once sync.Once
			uc.hookWrite = func() { once.Do(func() { close(inWrite) }) }
			_, err := conn.Write(make([]byte, 5<<20))
			writeErr <- err
		})
		select {
		case <-inWrite:
		case <-time.After(5 * time.Second):
			t.Fatal("the box never started its Write")
		}
		select {
		case <-e.done:
			t.Fatal("the box handler returned with its 5 MiB Write unread")
		default:
		}
		uc.Close()
		select {
		case err := <-writeErr:
			if err == nil {
				t.Fatal("the box's blocked Write completed, want the reset's error")
			}
		case <-time.After(time.Second):
			t.Fatal("the box's blocked Write did not fail within 1 s of Close")
		}
		waitDone(t, e.done, "the box handler")
	})

	t.Run("CloseWrite half-closes", func(t *testing.T) {
		boxRead := make(chan error, 1)
		uc, e := upgraded(t, context.Background(), func(conn net.Conn) {
			_, err := conn.Read(make([]byte, 1))
			boxRead <- err
			if err == io.EOF {
				conn.Write([]byte("bye"))
			}
		})
		defer uc.Close()
		if err := uc.CloseWrite(); err != nil {
			t.Fatalf("CloseWrite: %v", err)
		}
		select {
		case err := <-boxRead:
			if err != io.EOF {
				t.Fatalf("box conn Read = %v, want io.EOF", err)
			}
		case <-time.After(time.Second):
			t.Fatal("the box did not read EOF within 1 s of CloseWrite")
		}
		bye := make([]byte, 3)
		if _, err := io.ReadFull(uc, bye); err != nil || string(bye) != "bye" {
			t.Fatalf("hub read %q, %v; want bye", bye, err)
		}
		waitDone(t, e.done, "the box handler")
		if rest, err := io.ReadAll(uc); err != nil || len(rest) != 0 {
			t.Fatalf("after the box returned: %q, %v; want a clean end", rest, err)
		}
		if _, err := uc.Write([]byte("x")); err == nil {
			t.Fatal("Write after CloseWrite succeeded")
		}
		if err := uc.CloseWrite(); err != nil {
			t.Fatalf("second CloseWrite: %v", err)
		}
	})
}

// The context RoundTripUpgrade is given is the stream's: its end resets
// the stream while the hub waits for the in-band 101 (a hung app), and
// after it. x/net does not watch it while the request body is open, so
// this is RoundTripUpgrade's own doing; Task 3's release and backstop
// rest on it.
func TestRoundTripUpgradeEndsWithItsContext(t *testing.T) {
	t.Run("during the handshake", func(t *testing.T) {
		// The real deadline, so only the context can end this in time.
		old := upgradeHandshakeTimeout
		upgradeHandshakeTimeout = UpgradeHandshakeTimeout
		waiting := make(chan struct{})
		hookHandshake = func() { close(waiting) }
		t.Cleanup(func() { upgradeHandshakeTimeout, hookHandshake = old, nil })
		readErr := make(chan error, 1)
		ends := make(chan *boxEnd, 1)
		cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
			boxReadErr(conn, readErr) // hijacked, never answers
		}))
		e := newBoxEnd(ends)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errc := make(chan error, 1)
		go func() {
			resp, err := RoundTripUpgrade(ctx, cc, upgradeRequest("websocket"))
			if resp != nil {
				resp.Body.Close()
			}
			errc <- err
		}()
		<-e.req
		select {
		case <-waiting: // the marked 200 is in; the hub is reading for the 101
		case err := <-errc:
			t.Fatalf("RoundTripUpgrade returned before the handshake read: %v", err)
		}
		// And the box's Hijack has returned. The hub having the 200 does
		// not mean the box's flush has: x/net queues the reply to the
		// flush before the 200 goes out, but if the handler goroutine has
		// not taken it when the hub's reset lands, its select may see the
		// stream closed instead and Hijack fails ("http2: stream closed").
		// That is the box learning of the reset early, not a missing
		// reset; waiting here makes the conn's Read the one place it shows.
		select {
		case <-e.hijacked:
		case <-e.done:
			t.Fatal("the box handler returned without hijacking")
		}
		cancel()
		select {
		case err := <-errc:
			if !errors.Is(err, ErrUpgradeHandshake) || !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want ErrUpgradeHandshake from the context's end", err)
			}
		case <-time.After(time.Second):
			t.Fatal("RoundTripUpgrade did not return within 1 s of its context ending")
		}
		wantReset(t, readErr, e.done)
	})

	t.Run("after the 101", func(t *testing.T) {
		readErr := make(chan error, 1)
		ends := make(chan *boxEnd, 1)
		cc := h2Pair(t, hijackingBox(t, ends, func(r *http.Request, conn net.Conn, brw *bufio.ReadWriter) {
			writeIn(brw, the101)
			boxReadErr(conn, readErr)
		}))
		e := newBoxEnd(ends)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resp, err := RoundTripUpgrade(ctx, cc, upgradeRequest("websocket"))
		if err != nil {
			t.Fatalf("RoundTripUpgrade: %v", err)
		}
		defer resp.Body.Close()
		<-e.req
		cancel()
		wantReset(t, readErr, e.done)
		if _, err := resp.Body.(*UpgradeConn).Write([]byte("x")); err == nil {
			t.Fatal("Write after the context ended succeeded")
		}
	})
}
