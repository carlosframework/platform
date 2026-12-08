package edge

// The first box's half of held requests (region HA spec §25.3 H2, H3,
// §25.5 "Release", §25.15). A box that forwards an HA request, in region
// (forwardHA) or across regions (backhaulAttempt), may send it a second
// time only from a whole copy of its body, and the attempts it makes are
// counted in one place.
//
//   - H2, the copy: bufferBody with replay (edge.go), called once, before
//     the first send, and read under the one body bound (readBoundedBody).
//     A body is copied whole only when that changes nothing for a request
//     that is not replayable: no body, or a known Content-Length of at
//     most replayBodyLimit. Chunked and unknown-length bodies of any size
//     are never read here; they stream as today and are never replayed.
//   - H3, the budget: nextForwardAttempt, one counter per request, which
//     the front forward, the backhaul holder follow (§6.5) and the
//     backhaul connect fallback all spend. At most maxForwardAttempts, and
//     a handover answer is followed only when it answered attempt 1.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// replayBodyLimit is the largest body a first box copies whole (§25.5's
// bound table, §25.8 as amended by R3.6).
const replayBodyLimit = 64 << 10

// maxForwardAttempts is I4's limit: a request is forwarded at most twice.
const maxForwardAttempts = 2

// errHandoverFollow is a first attempt's handover answer that the
// forward's transport consumed, so it can be sent again; the proxy writes
// nothing for it.
var errHandoverFollow = errors.New("handover follow")

type forwardAttemptsKey struct{}

// withForwardAttempts is r carrying its attempt counter, installed once
// where a forward begins; a request that already carries one keeps it.
func withForwardAttempts(r *http.Request) *http.Request {
	if _, ok := r.Context().Value(forwardAttemptsKey{}).(*atomic.Int32); ok {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), forwardAttemptsKey{}, new(atomic.Int32)))
}

// forwardAttemptsSpent is how many forward attempts r has spent: none for
// a request that carries no counter.
func forwardAttemptsSpent(r *http.Request) int {
	if c, ok := r.Context().Value(forwardAttemptsKey{}).(*atomic.Int32); ok {
		return int(c.Load())
	}
	return 0
}

// nextForwardAttempt spends one of r's forward attempts and answers its
// number. ok is false once maxForwardAttempts are spent: the request is
// never sent a third time. A request with no counter is treated as on its
// last attempt, so nothing about it is ever followed.
func nextForwardAttempt(r *http.Request) (n int, ok bool) {
	c, has := r.Context().Value(forwardAttemptsKey{}).(*atomic.Int32)
	if !has {
		return maxForwardAttempts, true
	}
	n = int(c.Add(1))
	return n, n <= maxForwardAttempts
}

// wholeBody is a request body read whole into memory before its first
// send.
type wholeBody struct{ b []byte }

// replayable reports whether r's body may be copied whole to send again:
// none, or a known Content-Length of at most replayBodyLimit. Chunked and
// unknown-length bodies of any size never are.
func replayable(r *http.Request) bool {
	return len(r.TransferEncoding) == 0 && r.ContentLength >= 0 && r.ContentLength <= replayBodyLimit
}

// reader is a fresh reader over the copy.
func (c *wholeBody) reader() io.ReadCloser {
	if len(c.b) == 0 {
		return http.NoBody
	}
	return io.NopCloser(bytes.NewReader(c.b))
}

// request is r for one send of the copy: a fresh body reader, and its own
// header, marked ReplayableHeader only when marked (the first attempt).
// Expect is dropped: the body is already here, so nobody need be asked
// for it.
func (c *wholeBody) request(r *http.Request, marked bool) *http.Request {
	out := r.WithContext(r.Context())
	out.Header = r.Header.Clone()
	out.Header.Del("Expect")
	out.Header.Del(ReplayableHeader)
	if marked {
		out.Header.Set(ReplayableHeader, "1")
	}
	out.Body = c.reader()
	return out
}

// streamedBody is a client's body the proxy streams upstream, watched
// for its end: whether every byte of it has been read.
type streamedBody struct {
	io.ReadCloser
	want int64 // Content-Length, -1 when unknown
	n    int64 // read so far; only the reading goroutine touches it
	done atomic.Bool
	// closing: closeAfterEarlyAnswer asked the connection to close.
	closing atomic.Bool
}

func (b *streamedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err == io.EOF || (b.want >= 0 && b.n >= b.want) {
		b.done.Store(true)
	}
	return n, err
}

// watchBody is r with its body watched (streamedBody), when it has one.
func watchBody(r *http.Request) (*http.Request, *streamedBody) {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return r, nil
	}
	b := &streamedBody{ReadCloser: r.Body, want: r.ContentLength}
	out := r.WithContext(r.Context())
	out.Body = b
	return out, b
}

// closeAfterEarlyAnswer asks this box's connection with the client to
// close after the relayed answer when the upstream closes its own after
// it and the client's streamed body has not all been sent on: an upstream
// such as a draining box (R3.3) can answer before it has read the body.
// Closing tells the client not to reuse a connection it may still be
// writing on, and keeps net/http from discarding the rest of the body
// under the transport still sending it upstream (which cut the relayed
// answer short). A body that did all go upstream leaves the connection
// as it is.
//
// It runs when the answer's headers arrive and sets no deadline: the
// answer, however long it streams, is relayed in full first. Until then
// the transport's pending read of the client's body simply waits; a
// deadline on it here would fail that read mid-answer, and net/http
// cancels the request (and with it the upstream answer) on a failed body
// read. finishEarlyAnswer bounds the cleanup once the relay is done.
func closeAfterEarlyAnswer(w http.ResponseWriter, r *http.Request, body *streamedBody, resp *http.Response) {
	if body == nil || body.done.Load() || !resp.Close || r.ProtoMajor != 1 || resp.StatusCode == http.StatusSwitchingProtocols {
		return
	}
	w.Header().Set("Connection", "close")
	body.closing.Store(true)
}

// finishEarlyAnswer runs after the relay when closeAfterEarlyAnswer
// applied. Only now, with the whole answer relayed, it puts the client
// connection's read deadline exitLingerBound ahead, flushes the answer,
// then reads and discards the client's body itself until the body ends or
// that deadline passes. That read waits behind the transport's pending
// read, which the deadline interrupts; it must happen before the handler
// returns, because net/http, once the handler is done, aborts a pending
// read by resetting the read deadline to none and then drains the body
// with no bound. With the body ended or the deadline spent, that drain
// ends at once, and the connection closes within about exitLingerBound of
// the end of the answer. A client that keeps sending only lingers until
// the deadline.
func finishEarlyAnswer(w http.ResponseWriter, body *streamedBody) {
	if body == nil || !body.closing.Load() {
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(exitLingerBound))
	_ = rc.Flush()
	_, _ = io.Copy(io.Discard, body.ReadCloser)
}

// answerWithoutBody writes answer, a refusal given before the request's
// body was read: a fleet request held through the warm-up's bound
// (fleetwarm.go) answers 503 with its body still on the wire, and a
// client may have sent its headers and nothing more. Left alone, net/http
// would read that body with no bound, before the answer and after the
// handler. Instead, for a request with a body, it asks the connection to
// close (Connection: close, set before answer writes the header, so the
// client is told), writes answer, puts the read deadline exitLingerBound
// ahead, flushes the answer, and reads and discards the body until it
// ends or the deadline passes: the client gets its 503 and the handler
// returns within about exitLingerBound, however much of the body it
// sends.
func answerWithoutBody(w http.ResponseWriter, r *http.Request, answer func()) {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		answer()
		return
	}
	if r.ProtoMajor == 1 {
		w.Header().Set("Connection", "close")
	}
	answer()
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(exitLingerBound))
	_ = rc.Flush()
	_, _ = io.Copy(io.Discard, r.Body)
}
