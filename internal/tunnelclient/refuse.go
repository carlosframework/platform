package tunnelclient

// Refusing a tunnel stream (#511 R26, R27). A fleet box's tunnel can answer
// a stream with RST_STREAM REFUSED_STREAM, which RFC 9113 §8.7 defines as
// "not processed in any way": the hub then sends the request to another
// copy whatever its method. x/net's server has no handler API for that
// code: a handler that panics with http.ErrAbortHandler gets RST_STREAM
// INTERNAL_ERROR (handlerPanicRST, server.go:2329, v0.62.0). So a refused
// stream is reset that way, and refusingConn, the connection the server
// writes to, rewrites that one frame's error code to REFUSED_STREAM. Only
// a stream whose id the gate registered, and whose handler wrote nothing
// at all (no status, no 1xx, no byte, no flush), is ever rewritten.

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
)

// HTTP/2 frame header fields (RFC 9113 §4.1) and the codes rewritten.
const (
	frameHeaderLen    = 9
	frameRSTStream    = 0x3
	codeInternalError = 0x2
	codeRefusedStream = 0x7
)

// refusingConn is the tunnel connection as the box's h2 server sees it. It
// follows the frame boundaries of everything the server writes, and in the
// RST_STREAM frame of a stream refuse registered, an INTERNAL_ERROR code
// becomes REFUSED_STREAM. Every other byte passes through unchanged. A
// frame's bytes may span Writes: the four code bytes of a frame being
// rewritten are held until all four have arrived, which they do within the
// same flush, since the server only flushes whole frames.
type refusingConn struct {
	net.Conn
	mu      sync.Mutex
	refused map[uint32]bool // stream ids whose RST is to be rewritten
	hdr     [frameHeaderLen]byte
	hn      int  // header bytes collected for the current frame
	rem     int  // payload bytes left in the current frame
	rewrite bool // the current frame is a registered stream's RST_STREAM
	code    []byte
}

func newRefusingConn(c net.Conn) *refusingConn {
	return &refusingConn{Conn: c, refused: map[uint32]bool{}}
}

// refuse registers id: its next RST_STREAM INTERNAL_ERROR is rewritten.
func (c *refusingConn) refuse(id uint32) {
	c.mu.Lock()
	c.refused[id] = true
	c.mu.Unlock()
}

func (c *refusingConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]byte, 0, len(p)+4)
	for i := 0; i < len(p); {
		if c.rem == 0 {
			// Collecting a frame header.
			n := copy(c.hdr[c.hn:], p[i:])
			out = append(out, p[i:i+n]...)
			c.hn += n
			i += n
			if c.hn < frameHeaderLen {
				break
			}
			c.hn = 0
			length := int(c.hdr[0])<<16 | int(c.hdr[1])<<8 | int(c.hdr[2])
			sid := binary.BigEndian.Uint32(c.hdr[5:9]) & 0x7fffffff
			c.rem = length
			c.rewrite = c.hdr[3] == frameRSTStream && length == 4 && c.refused[sid]
			if c.rewrite {
				delete(c.refused, sid)
				c.code = c.code[:0]
			}
			continue
		}
		n := min(c.rem, len(p)-i)
		if !c.rewrite {
			out = append(out, p[i:i+n]...)
		} else {
			c.code = append(c.code, p[i:i+n]...)
			if len(c.code) == 4 {
				if binary.BigEndian.Uint32(c.code) == codeInternalError {
					binary.BigEndian.PutUint32(c.code, codeRefusedStream)
				}
				out = append(out, c.code...)
				c.rewrite = false
			}
		}
		c.rem -= n
		i += n
	}
	if _, err := c.Conn.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// refusal is one tunnel stream's refusal capability, on its request's
// context (Refuse, Draining).
type refusal struct {
	drain   <-chan struct{}
	w       *trackedWriter
	refused atomic.Bool
}

type refusalKey struct{}

// Refuse asks the tunnel to refuse r's stream with REFUSED_STREAM, so the
// hub may send the request to another copy whatever its method. It is for
// a request no app has read: the caller must not have written anything
// and must write nothing after a true answer, and return. It answers
// false, and changes nothing, when r did not come over a refusing fleet
// tunnel stream (a static tunnel, a link, the box's own listener) or
// something was already written; the caller then answers as before.
func Refuse(r *http.Request) bool {
	ref, _ := r.Context().Value(refusalKey{}).(*refusal)
	if ref == nil || ref.w.wrote.Load() {
		return false
	}
	ref.refused.Store(true)
	return true
}

// Draining reports whether ctx is a fleet tunnel stream's request on a box
// whose tunnel has begun its drain (Config.Drain closed).
func Draining(ctx context.Context) bool {
	ref, _ := ctx.Value(refusalKey{}).(*refusal)
	return ref != nil && closed(ref.drain)
}

// Refusable reports whether ctx is a fleet tunnel stream's request that
// Refuse could still refuse: nothing has been written to it.
func Refusable(ctx context.Context) bool {
	ref, _ := ctx.Value(refusalKey{}).(*refusal)
	return ref != nil && !ref.w.wrote.Load()
}

// DrainSignal is the drain of ctx's fleet tunnel stream: it closes when
// the box's tunnel drain begins. nil, which never closes, off a fleet
// tunnel stream.
func DrainSignal(ctx context.Context) <-chan struct{} {
	ref, _ := ctx.Value(refusalKey{}).(*refusal)
	if ref == nil {
		return nil
	}
	return ref.drain
}

// streamGate is the outermost handler of a fleet tunnel's streams. Once
// the drain has begun, a stream whose handler starts is refused before
// the wrapped handler (the upgrade shim, the box's edge, its activator,
// an app) sees it. Otherwise it serves the stream with a refusal on its
// context, and refuses it after all if the handler asked (Refuse) and
// wrote nothing.
type streamGate struct {
	h     http.Handler
	drain <-chan struct{}
	conn  *refusingConn
}

func (g streamGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, ok := h2StreamID(w)
	if !ok {
		// Not a stream this gate can name: never refused, served as ever.
		g.h.ServeHTTP(w, r)
		return
	}
	if closed(g.drain) {
		g.conn.refuse(id)
		panic(http.ErrAbortHandler)
	}
	tw := &trackedWriter{ResponseWriter: w}
	ref := &refusal{drain: g.drain, w: tw}
	g.h.ServeHTTP(tw, r.WithContext(context.WithValue(r.Context(), refusalKey{}, ref)))
	if ref.refused.Load() && !tw.wrote.Load() {
		// A stream the hub has already reset is closed on the server,
		// which then drops this handler's RST: registering its id would
		// only leave it in the map until the connection ends.
		if r.Context().Err() == nil {
			g.conn.refuse(id)
		}
		panic(http.ErrAbortHandler)
	}
}

// trackedWriter notes whether anything at all went to the stream: a
// status (1xx included), a byte or a flush.
type trackedWriter struct {
	http.ResponseWriter
	wrote atomic.Bool
}

func (t *trackedWriter) WriteHeader(code int) {
	t.wrote.Store(true)
	t.ResponseWriter.WriteHeader(code)
}

func (t *trackedWriter) Write(p []byte) (int, error) {
	t.wrote.Store(true)
	return t.ResponseWriter.Write(p)
}

func (t *trackedWriter) Flush() { _ = t.FlushError() }

func (t *trackedWriter) FlushError() error {
	t.wrote.Store(true)
	return http.NewResponseController(t.ResponseWriter).Flush()
}

func (t *trackedWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// h2StreamID is the HTTP/2 stream id behind w, x/net's server response
// writer (v0.62.0: *http2.responseWriter{rws *responseWriterState{stream
// *stream{id uint32}}}), read by reflection: the server exposes no other
// way to name a stream. Any other shape answers false, and the stream is
// then never refused (TestH2StreamIDReadsTheServersStream pins it).
func h2StreamID(w http.ResponseWriter) (uint32, bool) {
	v := reflect.ValueOf(w)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return 0, false
	}
	v = v.Elem()
	if v.Kind() != reflect.Struct || v.Type().PkgPath() != "golang.org/x/net/http2" || v.Type().Name() != "responseWriter" {
		return 0, false
	}
	for _, name := range []string{"rws", "stream"} {
		f := v.FieldByName(name)
		if !f.IsValid() || f.Kind() != reflect.Pointer || f.IsNil() {
			return 0, false
		}
		v = f.Elem()
		if v.Kind() != reflect.Struct {
			return 0, false
		}
	}
	id := v.FieldByName("id")
	if !id.IsValid() || id.Kind() != reflect.Uint32 || id.Uint() == 0 {
		return 0, false
	}
	return uint32(id.Uint()), true
}
