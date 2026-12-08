// Package vendortest is a scripted OpenAI-compatible vendor on httptest,
// for tests of the gateway. Each request takes the next Script pushed
// (FIFO), or, when none is queued, the default: Script{} if the request
// body has "stream": true, else Script{NonStream: true}.
//
// The responses themselves are internal/inference/fakevendor's Handler,
// which `carlos inference fake-vendor` serves too: this package adds the
// script queue, the recording, the signals and the connection seams a test
// needs, so the test fake and the dev fake cannot drift.
//
// The package sits beside internal/inference/vendor, not inside it: the go
// tool treats any path below a directory named vendor as vendored, so
// internal/inference/vendor/vendortest could not be imported.
//
// Every zero value in a Script means "off" (preflight F9): Script{} is a
// complete stream of DefaultChunks with DefaultUsage, [DONE] and a clean
// close. The response events, the content chunks then the tool call, are
// numbered from 1; Gate and FailAfter count them.
package vendortest

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// BeforeHeaders, as Script.Gate, holds the request before any byte of the
// response, the status line included: the gateway's Send blocks.
const BeforeHeaders = fakevendor.BeforeHeaders

// Key is the key the fake's Vendor sends; Requests shows it in
// Authorization.
const Key = "sk-vendortest"

// Canary is in every vendor-written error text the fake sends: refusal
// bodies and error events. A test asserts it never reaches a client or a
// log.
const Canary = fakevendor.Canary

// signalBuffer is the capacity of Finished and Gated. A send that finds
// the channel full is dropped (and logged) rather than stalling the fake.
const signalBuffer = 64

// DefaultChunks is the content of a Script with neither Chunks nor
// ToolCall.
func DefaultChunks() []string { return fakevendor.DefaultChunks() }

// DefaultUsage is the usage of a Script with neither Usage nor OmitUsage.
func DefaultUsage() wire.Usage { return fakevendor.DefaultUsage() }

// Script is one response: fakevendor.Script, documented there. Here a
// hold also ends when the fake closes, and an abandoned script never fires
// Finished.
type Script = fakevendor.Script

// Recorded is one request as the fake received it.
type Recorded struct {
	ID     string // the x-request-id the fake answered with
	Header http.Header
	Body   []byte
}

// Fake is the scripted vendor. Its server closes when the test ends.
type Fake struct {
	t      testing.TB
	srv    *httptest.Server
	ending chan struct{} // closed by Close: every hold ends
	close  sync.Once

	mu       sync.Mutex
	queue    []Script
	recorded []Recorded
	complete map[net.Conn]string // a script that ran to its end, by connection

	finished chan string
	gated    chan string

	// writeHook, when set (by this package's tests, before any request),
	// runs before every write to a connection and can hold or fail it.
	writeHook func(connWrite) error
}

type connKey struct{}

// New starts a fake for t.
func New(t testing.TB) *Fake {
	t.Helper()
	f := &Fake{
		t:        t,
		ending:   make(chan struct{}),
		complete: map[net.Conn]string{},
		finished: make(chan string, signalBuffer),
		gated:    make(chan string, signalBuffer),
	}
	f.srv = httptest.NewUnstartedServer(&fakevendor.Handler{
		Next:       f.next,
		Received:   f.received,
		Hold:       f.hold,
		Done:       f.done,
		Unexpected: f.unexpected,
	})
	f.srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, c)
	}
	f.srv.Config.ConnState = f.connState
	f.srv.Listener = &trackedListener{Listener: f.srv.Listener, f: f}
	f.srv.Start()
	t.Cleanup(f.Close)
	return f
}

// Close ends every hold, closes the server and waits for its handlers.
// After it returns, Finished and Gated hold every id they will ever
// carry. The test's cleanup calls it too; a second call does nothing.
func (f *Fake) Close() {
	f.close.Do(func() {
		close(f.ending)
		f.srv.Close()
	})
}

// Push queues s for the next request that finds no earlier script. An
// invalid script (see Valid) fails the test here.
func (f *Fake) Push(s Script) {
	f.t.Helper()
	if err := s.Valid(); err != nil {
		f.t.Fatalf("Push(%+v): %v", s, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, s)
}

// Requests is every request received so far, in arrival order. A request
// is recorded once its body is read, before any hold.
func (f *Fake) Requests() []Recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Recorded, len(f.recorded))
	for i, r := range f.recorded {
		out[i] = Recorded{ID: r.ID, Header: r.Header.Clone(), Body: append([]byte(nil), r.Body...)}
	}
	return out
}

// Finished receives a request's id once its scripted response has been
// written in full and the server is done with it: after the last byte of
// the response (the chunked terminator included) has gone to the socket,
// or, for FailAfter, after the connection has been closed. A refusal
// counts. A script abandoned because the client left never fires, nor does
// one where any write to the connection failed.
// Buffered (64); a full buffer drops the id and logs it.
func (f *Fake) Finished() <-chan string { return f.finished }

// Gated receives a request's id when it starts waiting at its gate.
// Buffered (64) like Finished.
func (f *Fake) Gated() <-chan string { return f.gated }

// URL is the API root to give vendor.HTTPConfig.BaseURL.
func (f *Fake) URL() string { return f.srv.URL + "/v1" }

// Vendor is a real vendor.NewHTTP, default client, aimed at the fake and
// sending Key.
func (f *Fake) Vendor(caps wire.Caps) vendor.Vendor {
	f.t.Helper()
	v, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: f.URL(), Key: func() string { return Key }, Caps: caps})
	if err != nil {
		f.t.Fatalf("vendortest: NewHTTP: %v", err)
	}
	return v
}

func (f *Fake) signal(ch chan string, what, id string) {
	select {
	case ch <- id:
	default:
		f.t.Logf("vendortest: %s buffer full; dropped %s", what, id)
	}
}

// connState fires Finished for a completed script once the server has
// finished the response on that connection: StateIdle comes after the
// response is flushed, StateClosed after an abort.
func (f *Fake) connState(c net.Conn, st http.ConnState) {
	if st != http.StateIdle && st != http.StateClosed && st != http.StateHijacked {
		return
	}
	f.mu.Lock()
	id, ok := f.complete[c]
	delete(f.complete, c)
	f.mu.Unlock()
	// A failed write on the connection, the server's own last write after
	// the handler returned included, means the response did not go out in
	// full: no Finished.
	if tc, tracked := c.(*trackedConn); ok && tracked && tc.writeFailed() {
		f.t.Logf("vendortest: %s not finished: a write to the client failed", id)
		return
	}
	if ok {
		f.signal(f.finished, "Finished", id)
	}
}

// done marks the request's script as run to its end; connState reports it.
func (f *Fake) done(r *http.Request, id string) {
	c, ok := r.Context().Value(connKey{}).(net.Conn)
	if !ok {
		f.t.Errorf("vendortest: request %s has no connection", id)
		return
	}
	f.mu.Lock()
	f.complete[c] = id
	f.mu.Unlock()
}

// hold waits at a gate; false means the client left or the test ended.
func (f *Fake) hold(r *http.Request, s Script, id string) bool {
	f.signal(f.gated, "Gated", id)
	select {
	case <-s.Release:
		return true
	case <-r.Context().Done():
		return false
	case <-f.ending:
		return false
	}
}

func (f *Fake) next(body []byte) Script {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) == 0 {
		return fakevendor.DefaultFor(body)
	}
	s := f.queue[0]
	f.queue = f.queue[1:]
	return s
}

// received records a request once its body is read, before any hold.
func (f *Fake) received(id string, r *http.Request, body []byte) {
	f.mu.Lock()
	f.recorded = append(f.recorded, Recorded{ID: id, Header: r.Header.Clone(), Body: body})
	f.mu.Unlock()
}

// unexpected fails the test: the gateway only ever posts chat completions.
func (f *Fake) unexpected(r *http.Request) {
	f.t.Errorf("vendortest: %s %s, want POST /v1/chat/completions", r.Method, r.URL.Path)
}

// connWrite is one write to a connection, as writeHook sees it.
type connWrite struct {
	Final bool // the connection's script has run to its end: these are the server's last bytes
	Seq   int  // 1-based, per connection
	Data  []byte
}

// trackedListener hands the server trackedConns.
type trackedListener struct {
	net.Listener
	f *Fake
}

func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &trackedConn{Conn: c, f: l.f}, nil
}

// trackedConn is a server connection that runs writeHook and remembers a
// failed write.
type trackedConn struct {
	net.Conn
	f *Fake

	mu     sync.Mutex
	seq    int
	failed bool
}

func (c *trackedConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.seq++
	seq := c.seq
	c.mu.Unlock()
	if h := c.f.writeHook; h != nil {
		c.f.mu.Lock()
		_, final := c.f.complete[c]
		c.f.mu.Unlock()
		if err := h(connWrite{Final: final, Seq: seq, Data: p}); err != nil {
			c.fail()
			return 0, err
		}
	}
	n, err := c.Conn.Write(p)
	if err != nil {
		c.fail()
	}
	return n, err
}

func (c *trackedConn) fail() {
	c.mu.Lock()
	c.failed = true
	c.mu.Unlock()
}

func (c *trackedConn) writeFailed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}
