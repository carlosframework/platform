package edge

// Long-lived responses a planned move cuts at its start (region HA spec
// §25.4 step 2, §25.8). A move waits up to its in-flight bound for the
// host's requests here to finish before it releases the host; an SSE
// stream or an upgraded connection never finishes on its own, so without
// this every move with one open waited the whole bound.
//
// The activator gives each request it serves a StreamEnd (WithStreamEnd)
// and keeps it per host while the request runs. The tenant proxies'
// response hook (classifyMoveStreams, around responseModifier) marks it
// when the response head says it is a stream: a 101 (an upgraded
// connection, a WebSocket) or a text/event-stream, of any encoding. It
// reads the head only and never wraps the body, so the trailer scrubs
// below keep their one closer, the proxy.
//
// Ending a stream cancels its request's context: the proxy stops copying
// and the connection is closed, as the connection drain does at its
// bound. The client reconnects (EventSource with Last-Event-ID) and is
// held by the move like any other request. End is a no-op for any other
// request, so an ordinary request keeps the move's bound.

import (
	"context"
	"mime"
	"net/http"
	"sync"
)

// StreamEnd is one proxied request a move may cut. Memory only.
type StreamEnd struct {
	cancel context.CancelFunc

	mu     sync.Mutex
	stream bool
	ending bool
}

type streamEndKey struct{}

// WithStreamEnd gives r a StreamEnd: r's context becomes cancellable by
// it, and the response hook finds it there.
func WithStreamEnd(r *http.Request) (*http.Request, *StreamEnd) {
	ctx, cancel := context.WithCancel(r.Context())
	s := &StreamEnd{cancel: cancel}
	return r.WithContext(context.WithValue(ctx, streamEndKey{}, s)), s
}

// End cuts the request if its response is a stream, now or as soon as
// its head says it is one. A request that never becomes one is not
// touched. Idempotent.
func (s *StreamEnd) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ending = true
	if s.stream {
		s.cancel()
	}
}

// Stream reports whether the response was marked as a stream.
func (s *StreamEnd) Stream() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stream
}

func (s *StreamEnd) mark() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream = true
	if s.ending {
		s.cancel()
	}
}

// MarkMoveStream marks the request's StreamEnd when resp's head says it
// is a stream: a 101, or a text/event-stream of any encoding. It reads
// resp's status and Content-Type only, and changes nothing in resp. A
// response whose request has no StreamEnd is left alone.
func MarkMoveStream(resp *http.Response) {
	if resp == nil || resp.Request == nil {
		return
	}
	s, _ := resp.Request.Context().Value(streamEndKey{}).(*StreamEnd)
	if s == nil {
		return
	}
	if resp.StatusCode == http.StatusSwitchingProtocols || isEventStream(resp.Header.Get("Content-Type")) {
		s.mark()
	}
}

// classifyMoveStreams is a tenant proxy's ModifyResponse: MarkMoveStream
// on the response head, first, then mod (responseModifier), unchanged.
func classifyMoveStreams(mod func(*http.Response) error) func(*http.Response) error {
	return func(resp *http.Response) error {
		MarkMoveStream(resp)
		return mod(resp)
	}
}

func isEventStream(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "text/event-stream"
}
