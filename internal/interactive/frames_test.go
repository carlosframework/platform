package interactive

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/runs"
)

const testOrigin = "http://127.0.0.1/"

// echoServer serves NewServer at maxFrame, echoing every frame it receives.
// On a refused frame it sends a KindEnd naming the refusal and closes, as
// every caller must: after any Receive error the connection is done.
func echoServer(t *testing.T, maxFrame int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		if ws.MaxPayloadBytes != MaxFrame {
			_ = SendJSON(ws, KindEnd, End{Reason: "wrong default", Exit: ws.MaxPayloadBytes})
			return
		}
		ws.MaxPayloadBytes = maxFrame
		for {
			kind, payload, err := Receive(ws)
			switch {
			case errors.Is(err, websocket.ErrFrameTooLarge):
				_ = SendJSON(ws, KindEnd, End{Reason: EndRefused, Detail: "too large"})
				return
			case errors.Is(err, ErrBadFrame):
				_ = SendJSON(ws, KindEnd, End{Reason: EndRefused, Detail: "bad frame"})
				return
			case err != nil:
				return
			}
			if err := SendFrame(ws, kind, payload, maxFrame); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	u, err := WebSocketURL(srv.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func dialT(t *testing.T, url string, maxFrame int) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := DialFrame(ctx, url, testOrigin, http.Header{HeaderToken: {"t"}}, maxFrame)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
	return ws
}

func wantRefusal(t *testing.T, ws *websocket.Conn, detail string) {
	t.Helper()
	kind, payload, err := Receive(ws)
	if err != nil || kind != KindEnd || !bytes.Contains(payload, []byte(detail)) {
		t.Fatalf("Receive() = %q, %q, %v; want an End with %q", kind, payload, err, detail)
	}
}

func TestResizeRoundTrip(t *testing.T) {
	p := ResizePayload(120, 40)
	if len(p) != 4 {
		t.Fatalf("len = %d", len(p))
	}
	if c, r, ok := ParseResize(p); c != 120 || r != 40 || !ok {
		t.Fatalf("ParseResize = %d, %d, %v", c, r, ok)
	}
	if _, _, ok := ParseResize(ResizePayload(1000, 1)); !ok {
		t.Error("1000x1 refused")
	}
	for name, p := range map[string][]byte{
		"3 bytes":   p[:3],
		"5 bytes":   append(ResizePayload(80, 24), 0),
		"0x0":       ResizePayload(0, 0),
		"cols 0":    ResizePayload(0, 24),
		"1001 cols": ResizePayload(1001, 24),
		"1001 rows": ResizePayload(80, 1001),
	} {
		if _, _, ok := ParseResize(p); ok {
			t.Errorf("%s: ParseResize ok", name)
		}
	}
}

func TestFramesRoundTripAndRefuseOversize(t *testing.T) {
	srv := echoServer(t, MaxFrame)
	ws := dialT(t, wsURL(t, srv), MaxFrame)

	for _, f := range []struct {
		kind    byte
		payload []byte
	}{
		{KindData, []byte("ls -l\r")},
		{KindResize, ResizePayload(120, 40)},
		{KindAlive, nil},
		{KindOpen, []byte(`{"schema":1}`)},
		{KindStatus, []byte(`{"state":"started"}`)},
		{KindEnd, []byte(`{"reason":"exited"}`)},
		{KindData, bytes.Repeat([]byte{0xff}, MaxFrame-1)}, // exactly MaxFrame on the wire
	} {
		if err := Send(ws, f.kind, f.payload); err != nil {
			t.Fatalf("Send(%q): %v", f.kind, err)
		}
		kind, payload, err := Receive(ws)
		if err != nil || kind != f.kind || !bytes.Equal(payload, f.payload) {
			t.Fatalf("echo of %q (%d bytes) = %q (%d bytes), %v", f.kind, len(f.payload), kind, len(payload), err)
		}
	}

	if err := SendJSON(ws, KindStatus, Status{State: StateWaiting}); err != nil {
		t.Fatal(err)
	}
	if kind, payload, err := Receive(ws); err != nil || kind != KindStatus || string(payload) != `{"state":"waiting"}` {
		t.Fatalf("SendJSON echo = %q, %q, %v", kind, payload, err)
	}

	// A frame of MaxFrame payload bytes is MaxFrame+1 on the wire: refused
	// before anything is written.
	if err := Send(ws, KindData, make([]byte, MaxFrame)); !errors.Is(err, ErrFrameTooBig) {
		t.Fatalf("Send of MaxFrame bytes = %v, want ErrFrameTooBig", err)
	}

	// The refused Send wrote nothing: the connection still echoes.
	if err := Send(ws, KindAlive, nil); err != nil {
		t.Fatal(err)
	}
	if kind, _, err := Receive(ws); err != nil || kind != KindAlive {
		t.Fatalf("after a refused Send: %q, %v", kind, err)
	}

	// A text message and an empty binary message are not frames.
	ws = dialT(t, wsURL(t, srv), MaxFrame)
	if err := websocket.Message.Send(ws, "d hello"); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, ws, "bad frame")
	ws = dialT(t, wsURL(t, srv), MaxFrame)
	if err := websocket.Message.Send(ws, []byte{}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, ws, "bad frame")

	// A sender that ignores the bound: the receiver at MaxFrame refuses it.
	ws = dialT(t, wsURL(t, srv), MaxFrame)
	if err := SendFrame(ws, KindData, make([]byte, MaxFrame), MaxFrame+1); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, ws, "too large")
}

func TestReceiveRefusesTextOnTheClient(t *testing.T) {
	srv := httptest.NewServer(NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		_ = websocket.Message.Send(ws, "x{}")
		_, _, _ = Receive(ws)
	}))
	t.Cleanup(srv.Close)
	ws := dialT(t, wsURL(t, srv), MaxFrame)
	if _, _, err := Receive(ws); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("Receive of a text message = %v, want ErrBadFrame", err)
	}
}

func TestRunFramesCarryAFullChunk(t *testing.T) {
	full := make([]byte, RunChunkHeader+runs.ChunkBytes) // 262,156
	if len(full) != 262156 {
		t.Fatalf("full payload is %d bytes", len(full))
	}
	for i := range full {
		full[i] = byte(i * 7)
	}

	srv := echoServer(t, RunMaxFrame)
	ws := dialT(t, wsURL(t, srv), RunMaxFrame)
	if err := SendFrame(ws, KindData, full, RunMaxFrame); err != nil {
		t.Fatal(err)
	}
	kind, payload, err := Receive(ws)
	if err != nil || kind != KindData || !bytes.Equal(payload, full) {
		t.Fatalf("full chunk echo: %q, %d bytes, %v", kind, len(payload), err)
	}
	if err := SendFrame(ws, KindData, append(full, 0), RunMaxFrame); !errors.Is(err, ErrFrameTooBig) {
		t.Fatalf("one byte more = %v, want ErrFrameTooBig", err)
	}

	// The same full frame to a session receiver (MaxFrame) is refused there.
	small := echoServer(t, MaxFrame)
	ws2 := dialT(t, wsURL(t, small), MaxFrame)
	if err := SendFrame(ws2, KindData, full, RunMaxFrame); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, ws2, "too large")

	// And a client dialled at MaxFrame refuses it from a RunMaxFrame server.
	ws3 := dialT(t, wsURL(t, srv), MaxFrame)
	if err := SendFrame(ws3, KindData, full, RunMaxFrame); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Receive(ws3); !errors.Is(err, websocket.ErrFrameTooLarge) {
		t.Fatalf("MaxFrame client given a full run frame: %v, want websocket.ErrFrameTooLarge", err)
	}
}

func TestDialRefusesAnotherSubprotocol(t *testing.T) {
	other := httptest.NewServer(websocket.Server{
		Handshake: func(c *websocket.Config, _ *http.Request) error {
			for _, p := range c.Protocol {
				if p == "x" {
					c.Protocol = []string{"x"}
					return nil
				}
			}
			return websocket.ErrBadWebSocketProtocol
		},
		Handler: func(ws *websocket.Conn) { ws.Close() },
	})
	t.Cleanup(other.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if ws, err := Dial(ctx, wsURL(t, other), testOrigin, nil); err == nil {
		ws.Close()
		t.Fatal("Dial to a server that wants subprotocol x succeeded")
	}

	// And NewServer refuses a client that does not offer Subprotocol.
	ours := echoServer(t, MaxFrame)
	cfg, err := websocket.NewConfig(wsURL(t, ours), testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Protocol = []string{"x"}
	if ws, err := cfg.DialContext(ctx); err == nil {
		ws.Close()
		t.Fatal("NewServer accepted a client offering only x")
	}
	cfg.Protocol = nil
	if ws, err := cfg.DialContext(ctx); err == nil {
		ws.Close()
		t.Fatal("NewServer accepted a client offering no subprotocol")
	}
}

func TestDialSendsHeaders(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(NewServer(func(ws *websocket.Conn) {
		got <- ws.Request().Header.Get(HeaderToken) + " " + ws.Config().Protocol[0]
		ws.Close()
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := Dial(ctx, wsURL(t, srv), testOrigin, http.Header{HeaderToken: {"secret"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if ws.MaxPayloadBytes != MaxFrame {
		t.Errorf("Dial's MaxPayloadBytes = %d", ws.MaxPayloadBytes)
	}
	select {
	case s := <-got:
		if s != "secret "+Subprotocol {
			t.Fatalf("server saw %q", s)
		}
	case <-ctx.Done():
		t.Fatal("handler never ran")
	}
}

// rawServer answers the WebSocket upgrade by hand, naming protocol in
// Sec-WebSocket-Protocol (none when it is ""), and then lets script write
// raw frames to the client. The connection closes when script returns.
func rawServer(t *testing.T, protocol string, script func(c net.Conn, w *bufio.Writer)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))
		if protocol != "" {
			fmt.Fprintf(rw, "Sec-WebSocket-Protocol: %s\r\n", protocol)
		}
		rw.WriteString("\r\n")
		if rw.Flush() != nil {
			return
		}
		script(c, rw.Writer)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// writeHold writes b and keeps the connection open until the client closes.
func writeHold(b ...[]byte) func(net.Conn, *bufio.Writer) {
	return func(c net.Conn, w *bufio.Writer) {
		for _, p := range b {
			w.Write(p)
		}
		w.Flush()
		_, _ = io.Copy(io.Discard, c)
	}
}

// writeClose writes b and closes the connection.
func writeClose(b ...[]byte) func(net.Conn, *bufio.Writer) {
	return func(c net.Conn, w *bufio.Writer) {
		for _, p := range b {
			w.Write(p)
		}
		w.Flush()
	}
}

func receiveFrom(t *testing.T, script func(net.Conn, *bufio.Writer)) (byte, []byte, error) {
	t.Helper()
	ws := dialT(t, wsURL(t, rawServer(t, Subprotocol, script)), MaxFrame)
	return Receive(ws)
}

// Unmasked server-to-client frames: FIN|opcode, then a 7-bit length.
const (
	finBinary   = 0x80 | websocket.BinaryFrame
	finText     = 0x80 | websocket.TextFrame
	finCont     = 0x80 | websocket.ContinuationFrame
	finPing     = 0x80 | websocket.PingFrame
	noFinBinary = websocket.BinaryFrame
)

func TestReceiveRefusesFragments(t *testing.T) {
	// A whole binary frame is one message.
	kind, payload, err := receiveFrom(t, writeHold([]byte{finBinary, 2, 'd', 'C'}))
	if err != nil || kind != KindData || string(payload) != "C" {
		t.Fatalf("whole frame: %q, %q, %v", kind, payload, err)
	}
	// So is one after a ping, which the reader answers and skips.
	kind, payload, err = receiveFrom(t, writeHold([]byte{finPing, 1, 'p'}, []byte{finBinary, 2, 'd', 'C'}))
	if err != nil || kind != KindData || string(payload) != "C" {
		t.Fatalf("after a ping: %q, %q, %v", kind, payload, err)
	}

	for name, wire := range map[string][][]byte{
		// "dA" + "dB" is one message, "dAdB"; it must never surface as
		// a data frame "A".
		"fragmented binary": {{noFinBinary, 2, 'd', 'A'}, {finCont, 2, 'd', 'B'}},
		"fragmented, whole frame after": {{noFinBinary, 2, 'd', 'A'}, {finCont, 2, 'd', 'B'},
			{finBinary, 2, 'd', 'C'}},
		"lone continuation": {{finCont, 2, 'd', 'B'}},
		"text":              {{finText, 2, 'd', 'T'}},
		"reserved bit":      {{finBinary | 0x40, 2, 'd', 'R'}},
		"empty":             {{finBinary, 0}},
	} {
		kind, payload, err := receiveFrom(t, writeHold(wire...))
		if !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: Receive = %q, %q, %v; want ErrBadFrame", name, kind, payload, err)
		}
	}
}

func TestReceiveRefusesTruncatedFrames(t *testing.T) {
	for name, wire := range map[string][]byte{
		"payload cut":     {finBinary, 3, 'd', 'A'},
		"no payload":      {finBinary, 3},
		"64-bit len, cut": {finBinary, 127, 0, 0, 0, 0, 0, 0, 0x01, 0x00, 'd'},
	} {
		kind, payload, err := receiveFrom(t, writeClose(wire))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: Receive = %q, %q, %v; want io.ErrUnexpectedEOF", name, kind, payload, err)
		}
	}
	for name, wire := range map[string][]byte{
		"length cut": {finBinary, 126, 0x01},
		"header cut": {finBinary},
	} {
		kind, payload, err := receiveFrom(t, writeClose(wire))
		if err == nil {
			t.Errorf("%s: Receive = %q, %q, nil; want an error", name, kind, payload)
		}
	}

	// A whole frame split across many transport writes is read whole.
	kind, payload, err := receiveFrom(t, func(c net.Conn, w *bufio.Writer) {
		for _, b := range []byte{finBinary, 4, 'd', 'A', 'B', 'C'} {
			w.WriteByte(b)
			w.Flush()
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = io.Copy(io.Discard, c)
	})
	if err != nil || kind != KindData || string(payload) != "ABC" {
		t.Fatalf("split frame: %q, %q, %v", kind, payload, err)
	}
	// And a 16-bit length frame cut short is refused, not shortened.
	long := append([]byte{finBinary, 126, 0x01, 0x00, 'd'}, bytes.Repeat([]byte{'z'}, 100)...)
	if kind, payload, err := receiveFrom(t, writeClose(long)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("long frame cut: %q, %d bytes, %v; want io.ErrUnexpectedEOF", kind, len(payload), err)
	}
}

// rawClient upgrades a plain TCP connection to srv by hand and returns it,
// so a test can write masked client frames byte by byte.
func rawClient(t *testing.T, srv *httptest.Server) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /x HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Protocol: %s\r\nOrigin: %s\r\n\r\n", srv.Listener.Addr(), Subprotocol, testOrigin)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v, %v", resp, err)
	}
	return c, br
}

// masked is a client frame of one byte of flags and opcode and a short
// payload, masked with the all-zero key (so the payload is sent as is).
func masked(b0 byte, payload string) []byte {
	return append([]byte{b0, 0x80 | byte(len(payload)), 0, 0, 0, 0}, payload...)
}

// The console door reads client frames: the same rules hold there.
func TestServerReceiveRefusesFragments(t *testing.T) {
	srv := echoServer(t, MaxFrame)
	readEnd := func(br *bufio.Reader) string {
		t.Helper()
		var hdr [2]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			t.Fatal(err)
		}
		p := make([]byte, hdr[1]&0x7f)
		if _, err := io.ReadFull(br, p); err != nil {
			t.Fatal(err)
		}
		return string(p)
	}

	c, br := rawClient(t, srv)
	c.Write(masked(finBinary, "dW"))
	if got := readEnd(br); got != "dW" {
		t.Fatalf("whole masked frame echoed as %q", got)
	}

	c, br = rawClient(t, srv)
	c.Write(masked(noFinBinary, "dA"))
	c.Write(masked(finCont, "dB"))
	if got := readEnd(br); !bytes.Contains([]byte(got), []byte("bad frame")) {
		t.Fatalf("fragmented message: server answered %q, want a bad frame refusal", got)
	}
}

func TestDialRequiresTheNegotiatedSubprotocol(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, answered := range []string{"", "x", Subprotocol + ", x"} {
		srv := rawServer(t, answered, writeHold())
		if ws, err := Dial(ctx, wsURL(t, srv), testOrigin, nil); err == nil {
			ws.Close()
			t.Errorf("server answering %q: Dial succeeded", answered)
		}
	}
	srv := rawServer(t, Subprotocol, writeHold())
	ws, err := Dial(ctx, wsURL(t, srv), testOrigin, nil)
	if err != nil {
		t.Fatalf("server answering %q: %v", Subprotocol, err)
	}
	ws.Close()
}

// TestDialRefusalCarriesStatusAndBody: a door that answers the upgrade with
// an HTTP refusal is a *RefusedError holding its status, its headers and
// its body, whole, including a body that arrives after the headers in a
// write of its own. It still matches websocket.ErrBadStatus.
func TestDialRefusalCarriesStatusAndBody(t *testing.T) {
	const body = `{"error":"interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on"}`
	big := `{"error":"` + string(bytes.Repeat([]byte("x"), 20<<10)) + `"}`
	for name, tc := range map[string]struct {
		status int
		body   string
		split  bool
	}{
		"json 409 in one write":       {http.StatusConflict, body, false},
		"json 429 after the headers":  {http.StatusTooManyRequests, body, true},
		"plain 404":                   {http.StatusNotFound, "404 page not found\n", false},
		"a 20 KiB body after a flush": {http.StatusServiceUnavailable, big, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)))
				w.WriteHeader(tc.status)
				if tc.split {
					w.(http.Flusher).Flush()
					time.Sleep(50 * time.Millisecond)
				}
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			ws, err := Dial(ctx, wsURL(t, srv), testOrigin, nil)
			if err == nil {
				ws.Close()
				t.Fatal("Dial succeeded against a refusal")
			}
			var re *RefusedError
			if !errors.As(err, &re) {
				t.Fatalf("Dial error = %T %v, want a *RefusedError", err, err)
			}
			if re.Status != tc.status || string(re.Body) != tc.body || re.Header.Get("Retry-After") != "7" {
				t.Fatalf("RefusedError = %d, %q (%d bytes), Retry-After %q; want %d and the body whole",
					re.Status, re.Body[:min(len(re.Body), 80)], len(re.Body), re.Header.Get("Retry-After"), tc.status)
			}
			if !errors.Is(err, websocket.ErrBadStatus) {
				t.Errorf("errors.Is(err, websocket.ErrBadStatus) = false")
			}
		})
	}
}

// TestDialRefusalBodyIsBounded: a refusal body longer than the handshake
// copy is cut short, never kept past MaxRefusalBody, and a body that never
// finishes ends with the dial's context.
func TestDialRefusalBodyIsBounded(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(2*MaxRefusalBody))
		w.WriteHeader(http.StatusConflict)
		w.Write(bytes.Repeat([]byte("y"), 2*MaxRefusalBody))
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Dial(ctx, wsURL(t, srv), testOrigin, nil)
	var re *RefusedError
	if !errors.As(err, &re) || re.Status != http.StatusConflict || len(re.Body) > MaxRefusalBody ||
		len(bytes.Trim(re.Body, "y")) != 0 {
		t.Fatalf("Dial = %v (%T); want a 409 RefusedError with at most %d bytes of the body", err, err, MaxRefusalBody)
	}

	// A body that stalls ends with the context.
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":`)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(stall.Close)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	start := time.Now()
	if _, err = Dial(ctx2, wsURL(t, stall), testOrigin, nil); err == nil {
		t.Fatal("stalled Dial succeeded")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("stalled Dial took %s", d)
	}
}

// TestHandshakeBoundsWhatARefusalConsumes (fix round 1, P2 3): a refusal
// whose body is huge, or never ends, is read only up to maxHandshake bytes
// in all; the dial ends then, by size, keeping at most MaxRefusalBody.
// net.Pipe is unbuffered, so what the server got written is exactly what
// the dial read.
func TestHandshakeBoundsWhatARefusalConsumes(t *testing.T) {
	y := bytes.Repeat([]byte("y"), 1024)
	for name, tc := range map[string]struct {
		head  string
		chunk []byte
	}{
		"a 1 TiB body": {"HTTP/1.1 409 Conflict\r\nContent-Length: 1099511627776\r\n\r\n", y},
		"a chunked stream without end": {"HTTP/1.1 409 Conflict\r\nTransfer-Encoding: chunked\r\n\r\n",
			append(append([]byte("400\r\n"), y...), "\r\n"...)},
		"a body that ends at the close": {"HTTP/1.1 409 Conflict\r\nConnection: close\r\n\r\n", y},
	} {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			t.Cleanup(func() { server.Close() })
			written := make(chan int, 1)
			go func() {
				br := bufio.NewReader(server)
				if _, err := http.ReadRequest(br); err != nil {
					written <- -1
					return
				}
				total := 0
				if _, err := io.WriteString(server, tc.head); err != nil {
					written <- -1
					return
				}
				total += len(tc.head)
				for {
					n, err := server.Write(tc.chunk)
					total += n
					if err != nil {
						written <- total
						return
					}
				}
			}()
			cfg, err := websocket.NewConfig("ws://pipe.test/x", testOrigin)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Protocol = []string{Subprotocol}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := time.Now()
			_, err = handshake(ctx, cfg, client, MaxFrame)
			var re *RefusedError
			// (x/net drains a body with a length or chunks; one that ends at
			// the close it does not, so less of it, or none, is kept.)
			if !errors.As(err, &re) || re.Status != http.StatusConflict || len(re.Body) > MaxRefusalBody ||
				len(bytes.Trim(re.Body, "y")) != 0 {
				t.Fatalf("handshake = %v (%T); want a 409 RefusedError with at most %d bytes of the body", err, err, MaxRefusalBody)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("the dial took %s: it ended by time, not size", d)
			}
			if n := <-written; n < 0 || n > maxHandshake {
				t.Fatalf("the dial read %d bytes of the response; the bound is %d", n, maxHandshake)
			}
		})
	}
}
