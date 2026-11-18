package tunnelclient

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// refuseRig is a box h2 server (serveConn with a drain) and the hub's
// ClientConn on the other end of a pipe.
//
//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
func refuseRig(t *testing.T, handler http.Handler, drain <-chan struct{}) *http2.ClientConn {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); serveConn(b, handler, DefaultLimits, drain) }()
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close(); b.Close(); <-done })
	return cc
}

//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
func refuseDo(t *testing.T, cc *http2.ClientConn, method, body string) (*http.Response, error) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, "https://shop.example.com/", rd)
	return cc.RoundTrip(req)
}

func refusedStream(err error) bool {
	var se http2.StreamError
	return errors.As(err, &se) && se.Code == http2.ErrCodeRefusedStream
}

// TestH2StreamIDReadsTheServersStream pins h2StreamID against x/net's own
// server: client streams are 1, 3, 5.
func TestH2StreamIDReadsTheServersStream(t *testing.T) {
	ids := make(chan uint32, 3)
	// A bare server: the handler gets x/net's own writer.
	cc := refuseRig(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := h2StreamID(w)
		ids <- id
	}), nil)
	for i := 0; i < 3; i++ {
		resp, err := refuseDo(t, cc, "GET", "")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	for _, want := range []uint32{1, 3, 5} {
		if got := <-ids; got != want {
			t.Fatalf("stream id %d, want %d", got, want)
		}
	}
	if _, ok := h2StreamID(&trackedWriter{}); ok {
		t.Fatal("a writer that is not x/net's named a stream")
	}
}

// TestRefuseSendsRefusedStream (#511 R26, R27): a fleet tunnel stream whose
// handler calls Refuse and writes nothing reaches the hub's ClientConn as
// http2.StreamError{Code: REFUSED_STREAM}, its body included. A stream
// that wrote first is not refused, and a handler's own ErrAbortHandler
// stays INTERNAL_ERROR: only registered streams are rewritten.
func TestRefuseSendsRefusedStream(t *testing.T) {
	var refusedAnswer atomic.Bool
	cc := refuseRig(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Mode") {
		case "refuse":
			refusedAnswer.Store(Refuse(r))
		case "wrote":
			w.WriteHeader(503)
			if Refuse(r) {
				t.Error("Refuse answered true after a status was written")
			}
		case "abort":
			panic(http.ErrAbortHandler)
		}
	}), make(chan struct{}))
	do := func(mode, method, body string) (*http.Response, error) {
		req, _ := http.NewRequest(method, "https://shop.example.com/", strings.NewReader(body))
		if body == "" {
			req.Body = nil
		}
		req.Header.Set("X-Mode", mode)
		return cc.RoundTrip(req)
	}
	for _, c := range []struct{ method, body string }{{"GET", ""}, {"POST", strings.Repeat("x", 100<<10)}} {
		_, err := do("refuse", c.method, c.body)
		// TestRefuseSendsRefusedStream
		if !refusedStream(err) || !refusedAnswer.Load() {
			t.Fatalf("%s refused: %v (Refuse answered %v)", c.method, err, refusedAnswer.Load())
		}
	}
	resp, err := do("wrote", "POST", "x")
	if err != nil || resp.StatusCode != 503 {
		t.Fatalf("a stream that wrote: %v %v", resp, err)
	}
	resp.Body.Close()
	var se http2.StreamError
	if _, err := do("abort", "POST", "x"); !errors.As(err, &se) || se.Code != http2.ErrCodeInternal {
		t.Fatalf("an unregistered reset: %v, want INTERNAL_ERROR", err)
	}
	if resp, err := do("", "GET", ""); err != nil || resp.StatusCode != 200 {
		t.Fatalf("the connection after refusals: %v %v", resp, err)
	}
}

// TestStreamGateRefusesOnceDraining: a stream whose handler starts after
// the drain is refused with REFUSED_STREAM before the wrapped handler
// runs (the gate alone, with no GOAWAY racing it).
func TestStreamGateRefusesOnceDraining(t *testing.T) {
	a, b := net.Pipe()
	drain := make(chan struct{})
	var calls atomic.Int32
	rc := newRefusingConn(b)
	done := make(chan struct{})
	go func() {
		defer close(done)
		//lint:ignore SA1019 serves the tunnel with the x/net server serveConn uses in production
		(&http2.Server{}).ServeConn(rc, &http2.ServeConnOpts{Handler: streamGate{h: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }), drain: drain, conn: rc}})
	}()
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(a)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cc.Close(); b.Close(); <-done }()
	if resp, err := refuseDo(t, cc, "POST", "before"); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	close(drain)
	if _, err := refuseDo(t, cc, "POST", "after"); !refusedStream(err) {
		t.Fatalf("a stream after the drain: %v, want REFUSED_STREAM", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("the wrapped handler ran %d times, want only before the drain", calls.Load())
	}
}

// TestRefusingConnRewritesOnlyRegisteredRST feeds frames split at every
// byte: only the registered stream's RST_STREAM INTERNAL_ERROR changes.
func TestRefusingConnRewritesOnlyRegisteredRST(t *testing.T) {
	frame := func(typ byte, sid uint32, payload []byte) []byte {
		h := []byte{byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)), typ, 0, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(h[5:], sid)
		return append(h, payload...)
	}
	code := func(c uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, c); return b }
	// A DATA frame whose payload looks like an RST header, an RST for an
	// unregistered stream, the registered stream's RST, a registered
	// stream's RST with another code, an empty frame.
	in := bytes.Join([][]byte{
		frame(0x0, 3, frame(frameRSTStream, 5, code(codeInternalError))),
		frame(frameRSTStream, 7, code(codeInternalError)),
		frame(frameRSTStream, 5, code(codeInternalError)),
		frame(frameRSTStream, 9, code(0x8)),
		frame(0x4, 0, nil),
	}, nil)
	want := bytes.Join([][]byte{
		frame(0x0, 3, frame(frameRSTStream, 5, code(codeInternalError))),
		frame(frameRSTStream, 7, code(codeInternalError)),
		frame(frameRSTStream, 5, code(codeRefusedStream)),
		frame(frameRSTStream, 9, code(0x8)),
		frame(0x4, 0, nil),
	}, nil)
	for split := 1; split < len(in); split++ {
		var out bytes.Buffer
		c := newRefusingConn(writerConn{&out})
		c.refuse(5)
		c.refuse(9)
		for i := 0; i < len(in); i += split {
			end := min(i+split, len(in))
			if n, err := c.Write(in[i:end]); err != nil || n != end-i {
				t.Fatalf("split %d: write %d %v", split, n, err)
			}
		}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("split %d:\n got %x\nwant %x", split, out.Bytes(), want)
		}
	}
}

type writerConn struct{ w io.Writer }

func (c writerConn) Write(p []byte) (int, error)    { return c.w.Write(p) }
func (writerConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (writerConn) Close() error                     { return nil }
func (writerConn) LocalAddr() net.Addr              { return nil }
func (writerConn) RemoteAddr() net.Addr             { return nil }
func (writerConn) SetDeadline(time.Time) error      { return nil }
func (writerConn) SetReadDeadline(time.Time) error  { return nil }
func (writerConn) SetWriteDeadline(time.Time) error { return nil }
