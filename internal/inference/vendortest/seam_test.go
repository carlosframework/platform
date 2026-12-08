package vendortest

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// These tests use the fake's connection seam (writeHook), so they live in
// the package.

func seamSend(t *testing.T, f *Fake, stream bool) (*vendor.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	body := `{"model":"m","stream":false}`
	if stream {
		body = `{"model":"m","stream":true}`
	}
	return f.Vendor(wire.Caps{}).Send(ctx, vendor.Request{Body: []byte(body), Stream: stream})
}

// TestFinishedAfterLastByte holds the server's last write on the
// connection (for a stream, the chunked terminator) and checks Finished
// cannot fire until that write has gone out.
func TestFinishedAfterLastByte(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      Script
		stream bool
		last   string // the held write must end with this
	}{
		{"stream", Script{}, true, "0\r\n\r\n"},
		{"non-stream", Script{NonStream: true}, false, "}"},
		{"refusal", Script{Status: 429}, true, "}"},
		{"fail after", Script{Chunks: []string{"a", "b"}, FailAfter: 1}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := New(t)
			held := make(chan string, 1)
			release := make(chan struct{})
			var once sync.Once
			open := func() { once.Do(func() { close(release) }) }
			// Registered after New, so it runs before the fake's Close,
			// which would otherwise wait on a held write after a failure.
			t.Cleanup(open)
			var holds atomic.Int32
			f.writeHook = func(w connWrite) error {
				if w.Final && holds.Add(1) == 1 {
					held <- string(w.Data)
					<-release
				}
				return nil
			}
			f.Push(tc.s)
			type sent struct {
				resp *vendor.Response
				err  error
			}
			got := make(chan sent, 1)
			go func() {
				r, err := seamSend(t, f, tc.stream)
				got <- sent{r, err}
			}()
			if tc.last == "" {
				// FailAfter writes nothing after the script ends: the abort
				// is the end, and Finished follows the close.
				s := <-got
				if s.err == nil {
					_, _ = io.ReadAll(s.resp.Body)
					s.resp.Body.Close()
				}
				waitFor(t, f.Finished(), "Finished")
				if n := holds.Load(); n != 0 {
					t.Errorf("%d writes after a FailAfter abort", n)
				}
				return
			}
			var data string
			select {
			case data = <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("the last write never came")
			}
			if !strings.HasSuffix(data, tc.last) {
				t.Errorf("held write %q, want it to end with %q", data, tc.last)
			}
			// The server goroutine is blocked inside the last write, so
			// nothing can arrive here unless Finished fired before it.
			select {
			case id := <-f.Finished():
				t.Fatalf("Finished %s fired before the last byte was written", id)
			default:
			}
			open()
			s := <-got
			if s.err == nil {
				_, _ = io.ReadAll(s.resp.Body)
				s.resp.Body.Close()
			}
			waitFor(t, f.Finished(), "Finished")
		})
	}
}

// TestNoFinishedAfterFailedWrite: when a write to the client fails, the
// response was not fully written, so Finished never fires; this includes
// the server's own last write after the handler returns.
func TestNoFinishedAfterFailedWrite(t *testing.T) {
	big := strings.Repeat("x", 128<<10) // past every server buffer, so the handler's own writes reach the connection
	for _, tc := range []struct {
		name   string
		s      Script
		stream bool
		fail   func(connWrite) bool
	}{
		{"stream, the terminator", Script{}, true, func(w connWrite) bool { return w.Final }},
		{"stream, an event", Script{Chunks: []string{"a", "b"}}, true, func(w connWrite) bool { return w.Seq == 2 }},
		{"non-stream, the last write", Script{NonStream: true}, false, func(w connWrite) bool { return w.Final }},
		{"non-stream, a handler write", Script{NonStream: true, Chunks: []string{big}}, false, func(w connWrite) bool { return w.Seq == 1 }},
		{"refusal, the last write", Script{Status: 500}, true, func(w connWrite) bool { return w.Final }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := New(t)
			var failed atomic.Int32
			f.writeHook = func(w connWrite) error {
				if failed.Load() == 0 && tc.fail(w) {
					failed.Add(1)
					return errors.New("injected write failure")
				}
				return nil
			}
			f.Push(tc.s)
			if resp, err := seamSend(t, f, tc.stream); err == nil {
				_, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			f.Close() // after Close, Finished holds every id it ever will
			if failed.Load() == 0 {
				t.Fatal("the injected failure never ran")
			}
			select {
			case id := <-f.Finished():
				t.Errorf("Finished %s fired for a response whose write failed", id)
			default:
			}
		})
	}
}

func waitFor(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(10 * time.Second):
		t.Fatalf("no %s within 10s", what)
		return ""
	}
}
