package inference

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// deadlineWriter is a ResponseWriter that takes write deadlines, records
// them, and can fail its writes.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
	failWrite bool
}

func (w *deadlineWriter) SetWriteDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

func (w *deadlineWriter) Write(p []byte) (int, error) {
	if w.failWrite {
		return 0, errors.New("connection reset")
	}
	return w.ResponseRecorder.Write(p)
}

func newDeadlineWriter() *deadlineWriter {
	return &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
}

// untouched reports whether nothing reached w.
func untouched(w *httptest.ResponseRecorder) bool {
	return w.Body.Len() == 0 && len(w.Header()) == 0 && !w.Flushed
}

func TestWriterDeadlineUnsupported(t *testing.T) {
	c := newFakeClock()
	rec := httptest.NewRecorder() // SetWriteDeadline is http.ErrNotSupported
	d := newDownstream(rec, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	if err := d.Respond(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte("{}")); !errors.Is(err, errCut) {
		t.Fatalf("Respond without a write deadline: %v, want errCut", err)
	}
	if !untouched(rec) {
		t.Fatalf("written without a deadline: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if err := d.Respond(http.StatusOK, nil, []byte("{}")); !errors.Is(err, errCut) {
		t.Fatalf("second Respond: %v, want errCut (the writer is cut)", err)
	}

	// The stream's Write likewise: no deadline, no byte, the header
	// included.
	rec = httptest.NewRecorder()
	d = newDownstream(rec, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	if err := d.Write([]byte("data: x\n\n")); !errors.Is(err, errCut) {
		t.Fatalf("Write without a write deadline: %v, want errCut", err)
	}
	if !untouched(rec) {
		t.Fatalf("streamed without a deadline: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if err := d.Write([]byte("data: y\n\n")); !errors.Is(err, errCut) || !untouched(rec) {
		t.Fatalf("second Write: %v, want errCut (the writer is cut)", err)
	}
}

// The first Write sends 200 and the SSE headers, once; every Write sets
// its own write deadline, min(request deadline, now + writeTimeout), and
// flushes.
func TestWriteStreamsUnderDeadline(t *testing.T) {
	c := newFakeClock()
	w := newDeadlineWriter()
	d := newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Hour))
	before := time.Now()
	if err := d.Write([]byte("data: 1\n\n")); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" ||
		w.Header().Get("Cache-Control") != "no-cache" || !w.Flushed {
		t.Fatalf("first Write: %d %v flushed %v", w.Code, w.Header(), w.Flushed)
	}
	c.Advance(time.Hour - 3*time.Second) // 3 s of the request left
	mid := time.Now()
	if err := d.Write([]byte("data: 2\n\n")); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if w.Body.String() != "data: 1\n\ndata: 2\n\n" {
		t.Fatalf("body %q", w.Body)
	}
	if len(w.deadlines) != 2 {
		t.Fatalf("%d write deadlines for 2 writes, want one each", len(w.deadlines))
	}
	if dl := w.deadlines[0]; dl.Before(before.Add(writeTimeout)) || dl.After(mid.Add(writeTimeout)) {
		t.Fatalf("first write deadline %v from now, want writeTimeout %v", dl.Sub(before), writeTimeout)
	}
	if dl := w.deadlines[1]; dl.Before(mid.Add(3*time.Second)) || dl.After(after.Add(3*time.Second)) {
		t.Fatalf("second write deadline %v from now, want the request's 3 s left", dl.Sub(mid))
	}
	if err := d.Respond(http.StatusOK, nil, nil); !errors.Is(err, errResponded) {
		t.Fatalf("Respond on a stream: %v, want errResponded", err)
	}

	// A Write after a whole response is refused too.
	w2 := newDeadlineWriter()
	d2 := newDownstream(w2, c.Now)
	d2.setDeadline(c.Now().Add(time.Minute))
	if err := d2.Respond(http.StatusOK, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := d2.Write([]byte("data: x\n\n")); !errors.Is(err, errResponded) || w2.Body.String() != "{}" {
		t.Fatalf("Write after Respond: %v, body %q", err, w2.Body)
	}
}

// The first Write at or past the deadline is refused with nothing written
// and no write deadline set: the writer checks before it touches the
// connection.
func TestWriteRefusesAtDeadline(t *testing.T) {
	c := newFakeClock()
	w := newDeadlineWriter()
	d := newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Second))
	if err := d.Write([]byte("data: 1\n\n")); err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Second)
	if err := d.Write([]byte("data: 2\n\n")); !errors.Is(err, errCut) {
		t.Fatalf("Write at the deadline: %v, want errCut", err)
	}
	if w.Body.String() != "data: 1\n\n" || len(w.deadlines) != 1 {
		t.Fatalf("body %q, %d deadlines: a write at the deadline reached the client", w.Body, len(w.deadlines))
	}
	if err := d.Write([]byte("data: 3\n\n")); !errors.Is(err, errCut) {
		t.Fatalf("Write after the refusal: %v, want errCut", err)
	}
}

// A failed write or flush marks the stream cut; Cut does too.
func TestWriteAfterCutOrFailedWrite(t *testing.T) {
	c := newFakeClock()
	w := newDeadlineWriter()
	d := newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	if err := d.Write([]byte("data: 1\n\n")); err != nil {
		t.Fatal(err)
	}
	d.Cut()
	if err := d.Write([]byte("data: 2\n\n")); !errors.Is(err, errCut) || w.Body.String() != "data: 1\n\n" {
		t.Fatalf("Write after Cut: %v, body %q", err, w.Body)
	}

	w = newDeadlineWriter()
	w.failWrite = true
	d = newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	if err := d.Write([]byte("data: 1\n\n")); !errors.Is(err, errCut) {
		t.Fatalf("a failed write: %v, want errCut", err)
	}
	w.failWrite = false
	if err := d.Write([]byte("data: 2\n\n")); !errors.Is(err, errCut) || w.Body.Len() != 0 {
		t.Fatalf("Write after a failed one: %v, body %q", err, w.Body)
	}
}

func TestRespondWritesUnderDeadline(t *testing.T) {
	c := newFakeClock()
	for _, tc := range []struct {
		name string
		left time.Duration
		want time.Duration // the write deadline's distance from wall now
	}{
		{"request deadline first", 3 * time.Second, 3 * time.Second},
		{"write timeout first", time.Hour, writeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDeadlineWriter()
			d := newDownstream(w, c.Now)
			d.setDeadline(c.Now().Add(tc.left))
			before := time.Now()
			if err := d.Respond(http.StatusTeapot, http.Header{"X-A": {"1"}}, []byte("body")); err != nil {
				t.Fatal(err)
			}
			after := time.Now()
			if w.Code != http.StatusTeapot || w.Body.String() != "body" || w.Header().Get("X-A") != "1" || !w.Flushed {
				t.Fatalf("wrote %d %v %q flushed %v", w.Code, w.Header(), w.Body, w.Flushed)
			}
			if len(w.deadlines) == 0 {
				t.Fatal("no write deadline set")
			}
			dl := w.deadlines[0]
			if dl.Before(before.Add(tc.want)) || dl.After(after.Add(tc.want)) {
				t.Fatalf("write deadline %v from now, want %v", dl.Sub(before), tc.want)
			}
			if err := d.Respond(http.StatusOK, nil, nil); !errors.Is(err, errResponded) {
				t.Fatalf("a second response: %v", err)
			}
		})
	}
}

func TestRespondRefusesAtDeadline(t *testing.T) {
	c := newFakeClock()
	w := newDeadlineWriter()
	d := newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Second))
	c.Advance(time.Second) // exactly at the deadline
	if err := d.Respond(http.StatusOK, nil, []byte("late")); !errors.Is(err, errCut) {
		t.Fatalf("Respond at the deadline: %v, want errCut", err)
	}
	if !untouched(w.ResponseRecorder) || len(w.deadlines) != 0 {
		t.Fatal("a write at the deadline reached the client")
	}

	// A writer whose deadline was never fixed refuses too.
	w2 := newDeadlineWriter()
	if err := newDownstream(w2, c.Now).Respond(http.StatusOK, nil, []byte("x")); !errors.Is(err, errCut) || !untouched(w2.ResponseRecorder) {
		t.Fatalf("Respond before register fixed the deadline: %v", err)
	}
}

func TestRespondAfterCutOrFailedWrite(t *testing.T) {
	c := newFakeClock()
	w := newDeadlineWriter()
	d := newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	d.Cut()
	if err := d.Respond(http.StatusOK, nil, []byte("x")); !errors.Is(err, errCut) || !untouched(w.ResponseRecorder) {
		t.Fatalf("Respond after Cut: %v", err)
	}

	w = newDeadlineWriter()
	w.failWrite = true
	d = newDownstream(w, c.Now)
	d.setDeadline(c.Now().Add(time.Minute))
	if err := d.Respond(http.StatusOK, nil, []byte("x")); !errors.Is(err, errCut) {
		t.Fatalf("a failed write: %v, want errCut", err)
	}
	d.mu.Lock()
	cut := d.cut
	d.mu.Unlock()
	if !cut {
		t.Fatal("a failed write did not mark the writer cut")
	}
}
