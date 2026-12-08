package inference

import (
	"errors"
	"net/http"
	"sync"
	"time"
)

// errCut is a write refused because the flight was cut or reached its
// deadline. Nothing more reaches the client.
var errCut = errors.New("inference: client stream cut")

// errResponded is a second Respond on one writer: a response goes out once.
var errResponded = errors.New("inference: response already written")

// downstream is a flight's writer: every byte after registration goes
// through it, error envelopes included ("The request lifecycle"). It is the
// one place the request deadline is enforced (§4.2): before each write it
// refuses once the flight's deadline has passed, and it bounds the write
// itself by min(request deadline, now + writeTimeout) (reading 7), so a
// write in progress never outlives the admitting token and a cut waits at
// most writeTimeout for it.
//
// Respond sends one whole response; Write streams, the first Write sending
// 200 and the SSE headers. A writer does one or the other.
type downstream struct {
	mu       sync.Mutex
	w        http.ResponseWriter
	rc       *http.ResponseController
	deadline time.Time        // the flight's; zero until register fixes it, which refuses every write
	now      func() time.Time // the server clock
	cut      bool
	wrote    bool // the status line is sent: by Respond, or by the first Write
	stream   bool // the status line was the first Write's: more Writes may follow
}

// sseHeader is a stream's response header, sent by its first Write.
var sseHeader = http.Header{
	"Content-Type":  {"text/event-stream"},
	"Cache-Control": {"no-cache"},
}

func newDownstream(w http.ResponseWriter, now func() time.Time) *downstream {
	return &downstream{w: w, rc: http.NewResponseController(w), now: now}
}

// setDeadline fixes the request deadline. register calls it once, after it
// unlocks: dw.mu is never taken while holding a gate's or the registry's
// mutex.
func (d *downstream) setDeadline(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadline = t
}

// Respond sends one whole response: a non-streaming body or a refusal
// after registration. It refuses with errCut, writing nothing, once the
// writer is cut, at or past the deadline, or when the write deadline
// cannot be set (no write without one). A failed write or flush marks the
// writer cut.
func (d *downstream) Respond(status int, h http.Header, body []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wrote {
		return errResponded
	}
	if err := d.armLocked(); err != nil {
		return err
	}
	d.wrote = true
	dst := d.w.Header()
	for k, vs := range h {
		dst[k] = append([]string(nil), vs...)
	}
	d.w.WriteHeader(status)
	if _, err := d.w.Write(body); err != nil {
		d.cut = true
		return errCut
	}
	if err := d.rc.Flush(); err != nil {
		d.cut = true
		return errCut
	}
	return nil
}

// Write sends p, one or more whole server-sent events, on the stream. The
// first Write sends 200 and the SSE headers. Like Respond it refuses with
// errCut, writing nothing, once the writer is cut, at or past the
// deadline, or when the write deadline cannot be set; the write and its
// flush both run under that one deadline, and a failure of either marks
// the writer cut. A Write after Respond is errResponded.
func (d *downstream) Write(p []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.wrote && !d.stream {
		return errResponded
	}
	if err := d.armLocked(); err != nil {
		return err
	}
	if !d.wrote {
		d.wrote, d.stream = true, true
		dst := d.w.Header()
		for k, vs := range sseHeader {
			dst[k] = append([]string(nil), vs...)
		}
		d.w.WriteHeader(http.StatusOK)
	}
	if _, err := d.w.Write(p); err != nil {
		d.cut = true
		return errCut
	}
	if err := d.rc.Flush(); err != nil {
		d.cut = true
		return errCut
	}
	return nil
}

// armLocked is the check before every write, under d.mu: not cut, the
// deadline not reached, and the write deadline set. Any failure marks the
// writer cut.
func (d *downstream) armLocked() error {
	if d.cut {
		return errCut
	}
	left := d.deadline.Sub(d.now())
	if left <= 0 {
		d.cut = true
		return errCut
	}
	// The fake clock's remaining life maps onto real time here: the
	// connection's deadline is wall time.
	if err := d.rc.SetWriteDeadline(time.Now().Add(min(left, writeTimeout))); err != nil {
		d.cut = true
		return errCut
	}
	return nil
}

// Cut marks the writer cut. It takes d.mu, so it returns only after any
// write in progress has finished or hit its write deadline; after it,
// nothing more is written.
func (d *downstream) Cut() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cut = true
}
