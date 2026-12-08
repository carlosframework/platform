package vendortest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

const streamBody = `{"model":"vendor-m","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
const plainBody = `{"model":"vendor-m","messages":[{"role":"user","content":"hi"}]}`

// result is one stream read to its end through the wire package, as the
// gateway's pump reads it.
type result struct {
	content   string
	toolCalls int
	usage     *wire.Usage
	done      bool  // [DONE] arrived
	vendorErr bool  // an error event arrived
	err       error // how the read ended: nil for a clean end
}

func readStream(t *testing.T, body io.Reader) result {
	t.Helper()
	return readEvents(t, wire.NewSSEReader(body, 1<<20))
}

func readEvents(t *testing.T, sr *wire.SSEReader) result {
	t.Helper()
	var res result
	rw := &wire.StreamRewriter{Alias: "alias", ClientUsage: true}
	for {
		ev, err := sr.Next()
		if errors.Is(err, io.EOF) {
			return res
		}
		if err != nil {
			res.err = err
			return res
		}
		if string(ev) == "[DONE]" {
			res.done = true
			continue
		}
		out, u, err := rw.Event(ev)
		if errors.Is(err, wire.ErrVendorError) {
			res.vendorErr = true
			continue
		}
		if err != nil {
			t.Fatalf("event %s: %v", ev, err)
		}
		if u != nil {
			res.usage = u
		}
		var chunk struct {
			Model   string
			Choices []struct {
				Delta struct {
					Content   string
					ToolCalls []json.RawMessage `json:"tool_calls"`
				}
			}
		}
		if err := json.Unmarshal(out, &chunk); err != nil {
			t.Fatalf("chunk %s: %v", out, err)
		}
		for _, c := range chunk.Choices {
			res.content += c.Delta.Content
			res.toolCalls += len(c.Delta.ToolCalls)
		}
	}
}

func sendTo(t *testing.T, v vendor.Vendor, ctx context.Context, body string) (*vendor.Response, error) {
	t.Helper()
	return v.Send(ctx, vendor.Request{Body: []byte(body), Stream: strings.Contains(body, `"stream":true`)})
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// waitID waits for the next id on ch, or fails.
func waitID(t *testing.T, ch <-chan string, what string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(10 * time.Second):
		t.Fatalf("no %s within 10s", what)
		return ""
	}
}

// none checks nothing is waiting on ch. It is a snapshot, used only where
// the fake's handler is known to be blocked, so nothing can arrive yet.
func none(t *testing.T, ch <-chan string, what string) {
	t.Helper()
	select {
	case id := <-ch:
		t.Fatalf("%s fired early: %s", what, id)
	default:
	}
}

func TestFakeScripts(t *testing.T) {
	caps := wire.Caps{StoreFalse: true}

	t.Run("default stream with usage", func(t *testing.T) {
		f := vendortest.New(t)
		v := f.Vendor(caps)
		if v.Caps().StoreFalse != true {
			t.Errorf("Vendor did not keep the caps")
		}
		resp, err := sendTo(t, v, ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		res := readStream(t, resp.Body)
		resp.Body.Close()
		if res.err != nil || !res.done || res.vendorErr {
			t.Fatalf("stream ended %+v", res)
		}
		if res.content != strings.Join(vendortest.DefaultChunks(), "") {
			t.Errorf("content %q", res.content)
		}
		if res.usage == nil || *res.usage != vendortest.DefaultUsage() {
			t.Errorf("usage %+v, want %+v", res.usage, vendortest.DefaultUsage())
		}
		if id := waitID(t, f.Finished(), "Finished"); id != resp.RequestID || id == "" {
			t.Errorf("Finished %q, response id %q", id, resp.RequestID)
		}
		reqs := f.Requests()
		if len(reqs) != 1 || string(reqs[0].Body) != streamBody || reqs[0].ID != resp.RequestID {
			t.Fatalf("Requests() = %+v", reqs)
		}
		if got := reqs[0].Header.Get("Authorization"); got != "Bearer "+vendortest.Key {
			t.Errorf("Authorization %q", got)
		}
	})

	t.Run("default follows a non-stream request", func(t *testing.T) {
		f := vendortest.New(t)
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), plainBody)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		out, u, err := wire.RewriteResponse(b, "alias")
		if err != nil || u == nil || *u != vendortest.DefaultUsage() {
			t.Fatalf("RewriteResponse(%s) = %s, %+v, %v", b, out, u, err)
		}
	})

	t.Run("scripted usage, chunks and tool call", func(t *testing.T) {
		f := vendortest.New(t)
		u := wire.Usage{Prompt: 100, Cached: 40, Completion: 9, Reasoning: 4}
		f.Push(vendortest.Script{Chunks: []string{"a", "b", "c"}, ToolCall: &wire.ToolCall{ID: "call_1", Name: "read", Arguments: `{"path":"x"}`}, Usage: &u})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		res := readStream(t, resp.Body)
		resp.Body.Close()
		if res.content != "abc" || res.toolCalls != 1 || res.usage == nil || *res.usage != u || !res.done {
			t.Errorf("got %+v", res)
		}
	})

	t.Run("without usage", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{OmitUsage: true})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		res := readStream(t, resp.Body)
		resp.Body.Close()
		if res.usage != nil || !res.done || res.err != nil {
			t.Errorf("got %+v, want a clean stream with no usage", res)
		}
		waitID(t, f.Finished(), "Finished")
	})

	t.Run("non-stream", func(t *testing.T) {
		f := vendortest.New(t)
		u := wire.Usage{Prompt: 3, Completion: 2}
		f.Push(vendortest.Script{NonStream: true, Chunks: []string{"he", "llo"}, Usage: &u})
		f.Push(vendortest.Script{NonStream: true, OmitUsage: true})
		v := f.Vendor(caps)
		for i, want := range []*wire.Usage{&u, nil} {
			resp, err := sendTo(t, v, ctxT(t), plainBody)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			_, got, err := wire.RewriteResponse(b, "alias")
			if err != nil || (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Errorf("response %d: usage %+v, %v; want %+v", i, got, err, want)
			}
			if i == 0 && !strings.Contains(string(b), `"content":"hello"`) {
				t.Errorf("body %s", b)
			}
		}
	})

	t.Run("refusal", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{Status: 429, RetryAfter: "7"})
		f.Push(vendortest.Script{Status: 400, Param: "temperature"})
		v := f.Vendor(caps)
		for _, want := range []vendor.RefusedError{{Status: 429, RetryAfter: 7 * time.Second}, {Status: 400, Param: "temperature"}} {
			_, err := sendTo(t, v, ctxT(t), streamBody)
			var re *vendor.RefusedError
			if !errors.As(err, &re) || *re != want {
				t.Errorf("err %v, want %+v", err, want)
			}
			waitID(t, f.Finished(), "Finished")
		}
	})

	t.Run("fail after N", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{Chunks: []string{"a", "b", "c"}, FailAfter: 2})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		res := readStream(t, resp.Body)
		resp.Body.Close()
		if res.content != "ab" || res.done || res.usage != nil || !errors.Is(res.err, io.ErrUnexpectedEOF) {
			t.Errorf("got %+v, want two chunks then an unexpected EOF", res)
		}
		if id := waitID(t, f.Finished(), "Finished"); id != resp.RequestID {
			t.Errorf("Finished %q, want %q", id, resp.RequestID)
		}
	})

	t.Run("non-stream fail after N", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{NonStream: true, FailAfter: 10})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), plainBody)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if len(b) != 10 || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("read %q, %v; want 10 bytes then an unexpected EOF", b, err)
		}
	})

	t.Run("gate and release", func(t *testing.T) {
		f := vendortest.New(t)
		rel := make(chan struct{})
		f.Push(vendortest.Script{Chunks: []string{"one", "two", "three"}, Gate: 1, Release: rel})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		sr := wire.NewSSEReader(resp.Body, 1<<20)
		first, err := sr.Next()
		if err != nil || !strings.Contains(string(first), `"content":"one"`) {
			t.Fatalf("first event %s, %v", first, err)
		}
		if id := waitID(t, f.Gated(), "Gated"); id != resp.RequestID {
			t.Errorf("Gated %q, want %q", id, resp.RequestID)
		}
		none(t, f.Finished(), "Finished")
		close(rel)
		rest := readEvents(t, sr)
		if rest.content != "twothree" || !rest.done || rest.usage == nil || rest.err != nil {
			t.Errorf("after release: %+v", rest)
		}
		if id := waitID(t, f.Finished(), "Finished"); id != resp.RequestID {
			t.Errorf("Finished %q, want %q", id, resp.RequestID)
		}
	})

	t.Run("gate before headers", func(t *testing.T) {
		f := vendortest.New(t)
		rel := make(chan struct{})
		f.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: rel})
		v := f.Vendor(caps)
		type sent struct {
			resp *vendor.Response
			err  error
		}
		got := make(chan sent, 1)
		go func() {
			r, err := sendTo(t, v, ctxT(t), streamBody)
			got <- sent{r, err}
		}()
		waitID(t, f.Gated(), "Gated")
		select {
		case s := <-got:
			t.Fatalf("Send returned before the release: %+v", s)
		default:
		}
		none(t, f.Finished(), "Finished")
		close(rel)
		s := <-got
		if s.err != nil {
			t.Fatal(s.err)
		}
		res := readStream(t, s.resp.Body)
		s.resp.Body.Close()
		if !res.done || res.usage == nil {
			t.Errorf("after release: %+v", res)
		}
		waitID(t, f.Finished(), "Finished")
	})

	t.Run("gate ends when the client leaves", func(t *testing.T) {
		f := vendortest.New(t)
		v := f.Vendor(caps)
		f.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
		f.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})

		// Held before headers: Send is waiting, and returns on cancel.
		ctx1, cancel1 := context.WithCancel(ctxT(t))
		got := make(chan error, 1)
		go func() {
			_, err := sendTo(t, v, ctx1, streamBody)
			got <- err
		}()
		first := waitID(t, f.Gated(), "Gated")
		cancel1()
		if err := <-got; !errors.Is(err, vendor.ErrUnreachable) {
			t.Errorf("err %v, want ErrUnreachable", err)
		}

		// Held after chunk 1: the client reads it, then leaves.
		ctx2, cancel2 := context.WithCancel(ctxT(t))
		resp, err := sendTo(t, v, ctx2, streamBody)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wire.NewSSEReader(resp.Body, 1<<20).Next(); err != nil {
			t.Fatal(err)
		}
		second := waitID(t, f.Gated(), "Gated")
		cancel2()
		resp.Body.Close()

		// A third request is served while both gates stay shut.
		resp, err = sendTo(t, v, ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		readStream(t, resp.Body)
		resp.Body.Close()
		if id := waitID(t, f.Finished(), "Finished"); id != resp.RequestID {
			t.Errorf("Finished %q, want the third request's %q", id, resp.RequestID)
		}

		// Once the fake has closed, Finished holds all it ever will: an
		// abandoned script never fires it.
		f.Close()
		for {
			select {
			case id := <-f.Finished():
				if id == first || id == second {
					t.Errorf("Finished fired for abandoned %s", id)
				}
				continue
			default:
			}
			break
		}
	})

	t.Run("zero values are off", func(t *testing.T) {
		f := vendortest.New(t)
		// Gate without a Release, and Gate and FailAfter left at zero:
		// a complete stream, no hold.
		f.Push(vendortest.Script{Gate: 1})
		f.Push(vendortest.Script{})
		v := f.Vendor(caps)
		for i := 0; i < 2; i++ {
			resp, err := sendTo(t, v, ctxT(t), streamBody)
			if err != nil {
				t.Fatal(err)
			}
			res := readStream(t, resp.Body)
			resp.Body.Close()
			if !res.done || res.err != nil || res.usage == nil {
				t.Errorf("script %d: %+v", i, res)
			}
		}
		none(t, f.Gated(), "Gated")
	})

	t.Run("error event", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{Chunks: []string{"x"}, ErrorEvent: true})
		resp, err := sendTo(t, f.Vendor(caps), ctxT(t), streamBody)
		if err != nil {
			t.Fatal(err)
		}
		res := readStream(t, resp.Body)
		resp.Body.Close()
		if res.content != "x" || !res.vendorErr || res.done || res.usage != nil || res.err != nil {
			t.Errorf("got %+v, want a chunk, the error event and a clean close", res)
		}
		waitID(t, f.Finished(), "Finished")
	})

	t.Run("fifo", func(t *testing.T) {
		f := vendortest.New(t)
		f.Push(vendortest.Script{Chunks: []string{"first"}})
		f.Push(vendortest.Script{Chunks: []string{"second"}})
		v := f.Vendor(caps)
		for _, want := range []string{"first", "second", strings.Join(vendortest.DefaultChunks(), "")} {
			resp, err := sendTo(t, v, ctxT(t), streamBody)
			if err != nil {
				t.Fatal(err)
			}
			res := readStream(t, resp.Body)
			resp.Body.Close()
			if res.content != want {
				t.Errorf("content %q, want %q", res.content, want)
			}
		}
	})
}

// TestFakeRejectsBadScripts: a script that cannot mean anything fails at
// Push (through Valid), not as a hang later.
func TestFakeRejectsBadScripts(t *testing.T) {
	rel := make(chan struct{})
	for _, tc := range []struct {
		name string
		s    vendortest.Script
	}{
		{"gate past the last chunk", vendortest.Script{Chunks: []string{"a"}, Gate: 2, Release: rel}},
		{"gate past the default chunks", vendortest.Script{Gate: 3, Release: rel}},
		{"fail past the last chunk", vendortest.Script{Chunks: []string{"a"}, FailAfter: 2}},
		{"negative fail", vendortest.Script{FailAfter: -1}},
		{"gate below BeforeHeaders", vendortest.Script{Gate: -2, Release: rel}},
		{"chunk gate on a refusal", vendortest.Script{Status: 500, Gate: 1, Release: rel}},
		{"fail on a refusal", vendortest.Script{Status: 500, FailAfter: 1}},
		{"chunk gate on non-stream", vendortest.Script{NonStream: true, Gate: 1, Release: rel}},
		{"1xx status", vendortest.Script{Status: 101}},
		{"status 600", vendortest.Script{Status: 600}},
		{"usage and OmitUsage", vendortest.Script{Usage: &wire.Usage{}, OmitUsage: true}},
	} {
		if err := tc.s.Valid(); err == nil {
			t.Errorf("%s: Valid accepted %+v", tc.name, tc.s)
		}
	}
	for _, s := range []vendortest.Script{
		{},
		{Gate: 1},
		{Gate: 2, Release: rel},
		{Gate: vendortest.BeforeHeaders, Release: rel, Status: 503},
		{Chunks: []string{}, ToolCall: &wire.ToolCall{ID: "c", Name: "n"}, Gate: 1, FailAfter: 1, Release: rel},
		{NonStream: true, FailAfter: 5},
		{Status: 429, RetryAfter: "3"},
	} {
		if err := s.Valid(); err != nil {
			t.Errorf("Valid(%+v): %v", s, err)
		}
	}
}
