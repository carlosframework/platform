package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// ---- the streaming client ----

// streamBody is a streaming completion request for fast; usage asks for
// the usage chunk (stream_options.include_usage).
func streamBody(usage bool) string {
	if usage {
		return chatBody("fast", `"stream":true,"stream_options":{"include_usage":true}`)
	}
	return chatBody("fast", `"stream":true`)
}

// streamResp is a streaming response as its client reads it, event by
// event. raw keeps every body byte the client has read.
type streamResp struct {
	status int
	header http.Header
	err    error // the request failed before a response
	body   io.ReadCloser
	raw    bytes.Buffer
	sr     *wire.SSEReader
}

// open posts body with bearer and returns once the response's headers are
// in, or the request failed.
func (c *client) open(ctx context.Context, url, bearer, body string) *streamResp {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		return &streamResp{err: err}
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return &streamResp{err: err}
	}
	sr := &streamResp{status: resp.StatusCode, header: resp.Header, body: resp.Body}
	sr.sr = wire.NewSSEReader(io.TeeReader(resp.Body, &sr.raw), 1<<20)
	return sr
}

// stream is one streaming request in progress: its client, its cancel and
// the response once the headers are in.
type stream struct {
	c      *client
	cancel context.CancelFunc
	resp   chan *streamResp
	got    *streamResp // the response, once headers has seen it
}

// startStream opens a stream in the background; its headers may wait on
// a vendor gate.
func (rs *relayServer) startStream(bearer, body string) *stream {
	ctx, cancel := context.WithCancel(rs.t.Context())
	s := &stream{c: newClient(), cancel: cancel, resp: make(chan *streamResp, 1)}
	go func() { s.resp <- s.c.open(ctx, rs.url, bearer, body) }()
	rs.t.Cleanup(cancel)
	return s
}

// headers waits for the stream's response, which must be a 200 event
// stream.
func (s *stream) headers(t *testing.T) *streamResp {
	t.Helper()
	if s.got == nil {
		r := recv(t, s.resp, "the stream's headers")
		if r.err != nil || r.status != http.StatusOK {
			t.Fatalf("stream: %d %v, want 200", r.status, r.err)
		}
		t.Cleanup(func() { _ = r.body.Close() })
		s.got = r
	}
	return s.got
}

// next reads one event's data, failing the test on an error.
func (s *stream) next(t *testing.T) []byte {
	t.Helper()
	r := s.headers(t)
	ev, err := r.sr.Next()
	if err != nil {
		t.Fatalf("reading an event: %v (read so far %q)", err, r.raw.String())
	}
	return ev
}

// rest reads the events up to the end of the body; err is io.EOF for a
// clean end and anything else for an aborted connection.
func (s *stream) rest(t *testing.T) ([][]byte, error) {
	t.Helper()
	r := s.headers(t)
	var evs [][]byte
	for {
		ev, err := r.sr.Next()
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
}

// wantCleanEnd reads to the end and fails unless the stream ended cleanly
// with [DONE] as its last event.
func (s *stream) wantCleanEnd(t *testing.T) [][]byte {
	t.Helper()
	evs, err := s.rest(t)
	if !errors.Is(err, io.EOF) || len(evs) == 0 || string(evs[len(evs)-1]) != "[DONE]" {
		t.Fatalf("stream ended with %v after %q, want [DONE] and a clean end", err, evs)
	}
	return evs
}

// wantStreamAborted reads to the end and fails unless the connection was
// aborted: a transport error, never a clean end, and no [DONE] or error
// event among what arrived.
func (s *stream) wantStreamAborted(t *testing.T) {
	t.Helper()
	evs, err := s.rest(t)
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("stream ended cleanly (%v) after %q, want the connection aborted", err, evs)
	}
	for _, ev := range evs {
		if string(ev) == "[DONE]" || bytes.Contains(ev, []byte(`"error"`)) {
			t.Fatalf("an aborted stream carried %q", ev)
		}
	}
}

// wantUsage75 fails unless st is DefaultUsage's settlement on fast:
// usage on the vendor's figures, charge 75, vendor cost 48.
func wantUsage75(t *testing.T, st store.Settlement) {
	t.Helper()
	if st.Reason != store.ReasonUsage || st.Usage != (store.Usage{Input: 20, CachedInput: 5, Output: 10, Reasoning: 3}) ||
		st.Charge != 75 || st.VendorCostUSD != 48 {
		t.Fatalf("settlement %s usage %+v charge %d vendor %d, want usage on the vendor's figures: 75, 48",
			st.Reason, st.Usage, st.Charge, st.VendorCostUSD)
	}
}

// wantAtHold fails unless st charged reason at its hold.
func wantAtHold(t *testing.T, st store.Settlement, reason string) {
	t.Helper()
	if st.Reason != reason || st.Hold == 0 || st.Charge != st.Hold {
		t.Fatalf("settlement %s charge %d hold %d, want %s at the hold", st.Reason, st.Charge, st.Hold, reason)
	}
}

// settledFor is the settlement of the flight f.
func (rs *relayServer) settledFor(f *flight) store.Settlement {
	rs.t.Helper()
	st, ok := rs.ledger.settlement(f.id)
	if !ok {
		rs.t.Fatalf("request %s has no settlement", f.id)
	}
	return st
}

// otherFlight is a registered flight that is none of seen.
func (rs *relayServer) otherFlight(seen ...*flight) *flight {
	rs.t.Helper()
	rs.s.reg.mu.Lock()
	defer rs.s.reg.mu.Unlock()
	for f := range rs.s.reg.flights {
		known := false
		for _, g := range seen {
			known = known || f == g
		}
		if !known {
			return f
		}
	}
	rs.t.Fatalf("no new flight registered")
	return nil
}

// chunkJSON decodes one relayed chunk.
func chunkJSON(t *testing.T, ev []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(ev, &m); err != nil {
		t.Fatalf("event %q: %v", ev, err)
	}
	return m
}

// ---- relaying and settling ----

// A stream is relayed with SSE headers, its usage chunk forwarded only
// when the client asked for it, and settled on the vendor's figures either
// way: upstream always asks for usage (§8.4).
func TestStreamRelaysAndSettles(t *testing.T) {
	for _, asked := range []bool{true, false} {
		t.Run(map[bool]string{true: "usage asked", false: "usage not asked"}[asked], func(t *testing.T) {
			rs := newRelayServer(t)
			s := rs.startStream(rs.key, streamBody(asked))
			r := s.headers(t)
			if ct, cc := r.header.Get("Content-Type"), r.header.Get("Cache-Control"); ct != "text/event-stream" || cc != "no-cache" {
				t.Fatalf("headers Content-Type %q Cache-Control %q", ct, cc)
			}
			evs := s.wantCleanEnd(t)
			var content strings.Builder
			usageChunks := 0
			for _, ev := range evs[:len(evs)-1] {
				m := chunkJSON(t, ev)
				if _, ok := m["usage"]; ok {
					usageChunks++
					var u struct {
						Prompt int64 `json:"prompt_tokens"`
					}
					if err := json.Unmarshal(m["usage"], &u); err != nil || u.Prompt != 20 {
						t.Fatalf("usage chunk %s", ev)
					}
				}
				var c struct {
					Choices []struct {
						Delta struct {
							Content string `json:"content"`
						} `json:"delta"`
					} `json:"choices"`
				}
				_ = json.Unmarshal(ev, &c)
				for _, ch := range c.Choices {
					content.WriteString(ch.Delta.Content)
				}
			}
			if content.String() != "Hello, world" {
				t.Fatalf("content %q", content.String())
			}
			if want := map[bool]int{true: 1, false: 0}[asked]; usageChunks != want {
				t.Fatalf("%d usage chunks, want %d", usageChunks, want)
			}
			if !asked && strings.Contains(r.raw.String(), "usage") {
				t.Fatalf("usage reached a client that did not ask: %s", r.raw.String())
			}
			up := rs.fake.Requests()[0].Body
			if !bytes.Contains(up, []byte(`"stream":true`)) || !bytes.Contains(up, []byte(`"stream_options":{"include_usage":true}`)) {
				t.Fatalf("upstream body %s: want stream with include_usage", up)
			}
			rs.quiesce()
			st := rs.settledOnly()
			wantUsage75(t, st)
			if st.FirstByteAt.IsZero() || st.VendorRequestID != rs.fake.Requests()[0].ID {
				t.Fatalf("first byte %v vendor id %q", st.FirstByteAt, st.VendorRequestID)
			}
			if got := rs.available("acme"); got != startBalance-75 {
				t.Fatalf("available %d, want %d", got, startBalance-75)
			}
		})
	}
}

// model is the alias in every chunk, the usage chunk included; the
// vendor's model id never reaches the client (§2.3).
func TestModelRewrittenInEveryChunk(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Chunks: []string{"a", "b", "c", "d"}, ToolCall: &wire.ToolCall{ID: "call_1", Name: "f", Arguments: "{}"}})
	s := rs.startStream(rs.key, streamBody(true))
	evs := s.wantCleanEnd(t)
	if len(evs) != 8 { // 4 chunks, the tool call, finish, usage, [DONE]
		t.Fatalf("%d events, want 8: %q", len(evs), evs)
	}
	for _, ev := range evs[:len(evs)-1] {
		if m := chunkJSON(t, ev); string(m["model"]) != `"fast"` {
			t.Fatalf("chunk model %s, want fast: %s", m["model"], ev)
		}
	}
	if raw := s.headers(t).raw.String(); strings.Contains(raw, "vendor-model-1") {
		t.Fatalf("the vendor model reached the client: %s", raw)
	}
	rs.quiesce()
	wantUsage75(t, rs.settledOnly())
}

// A stream that completes without a usage object settles at the hold
// (§8.4); the client still gets its [DONE].
func TestStreamNoUsageAtHold(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{OmitUsage: true})
	s := rs.startStream(rs.key, streamBody(true))
	s.wantCleanEnd(t)
	rs.quiesce()
	wantAtHold(t, rs.settledOnly(), store.ReasonNoUsage)
}

// A vendor failure after the first byte: the 200 is on the wire, so the
// client reads the in-stream error event and a clean close (§2.3), and
// the request is charged at the hold, vendor_error. The vendor's words
// reach neither the client nor the log.
func TestStreamVendorFailureInStreamError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script vendortest.Script
		events int // events relayed before the error
	}{
		{"error event", vendortest.Script{ErrorEvent: true}, 2},
		{"read failure", vendortest.Script{FailAfter: 1}, 1},
		// Cached above prompt cannot be charged: the two chunks and the
		// finish went out, the usage chunk is refused.
		{"unchargeable figures", vendortest.Script{Usage: &wire.Usage{Prompt: 1, Cached: 2}}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := newRelayServer(t)
			rs.fake.Push(tc.script)
			s := rs.startStream(rs.key, streamBody(true))
			r := s.headers(t)
			if _, err := s.rest(t); !errors.Is(err, io.EOF) {
				t.Fatalf("stream ended with %v, want a clean close after the error event", err)
			}
			want := wire.StreamError(wire.MsgStreamVendorError.Err(""))
			raw := r.raw.Bytes()
			if !bytes.HasSuffix(raw, want) {
				t.Fatalf("body %q\nwant it to end with %q", raw, want)
			}
			if n := bytes.Count(raw, []byte("data: ")); n != tc.events+1 {
				t.Fatalf("%d events, want %d and the error: %q", n, tc.events, raw)
			}
			if bytes.Contains(raw, []byte("[DONE]")) || bytes.Contains(raw, []byte(vendortest.Canary)) {
				t.Fatalf("body %q: no [DONE] and no vendor words", raw)
			}
			rs.quiesce()
			wantAtHold(t, rs.settledOnly(), store.ReasonVendorError)
			for _, l := range rs.logs.Lines() {
				if strings.Contains(l, vendortest.Canary) {
					t.Fatalf("log line carries the vendor's words: %s", l)
				}
			}
		})
	}
}

// A stream whose first byte cannot be saved is answered 503 with no
// vendor byte (reading 2), and its vendor stream is still read to the end
// and settled on the vendor's figures.
func TestStreamFirstByteNotSaved503(t *testing.T) {
	rs := newRelayServer(t)
	rs.ledger.fail("MarkFirstByte", errBoom)
	ch := make(chan response, 1)
	go func() { ch <- rs.post(rs.key, streamBody(true)) }()
	rs.clock.advanceTo(t, 100*time.Millisecond)
	rs.clock.advanceTo(t, 200*time.Millisecond)
	r := recv(t, ch, "the response")
	wantRefusal(t, r, retryLater())
	rs.quiesce()
	st := rs.settledOnly()
	if st.Reason != store.ReasonUsage || st.Charge != 75 || !st.FirstByteAt.IsZero() {
		t.Fatalf("settled %s charge %d first byte %v, want usage 75 with none", st.Reason, st.Charge, st.FirstByteAt)
	}
}

// ---- cuts ----

// Review Focus 3: a client that leaves between the last content chunk and
// the usage chunk pays the vendor's figures, never the hold or bytes/4.
func TestCutBeforeUsageChunkChargesActual(t *testing.T) {
	for _, asked := range []bool{true, false} {
		t.Run(map[bool]string{true: "usage asked", false: "usage not asked"}[asked], func(t *testing.T) {
			rs := newRelayServer(t)
			rel := make(chan struct{})
			rs.fake.Push(vendortest.Script{Gate: 2, Release: rel}) // both content chunks, then the gate
			s := rs.startStream(rs.key, streamBody(asked))
			s.next(t)
			s.next(t)
			recv(t, rs.fake.Gated(), "the gate after the last content chunk")
			f := rs.onlyFlight()
			s.cancel()
			recv(t, f.done, "the handler's finish")
			if f.cutReason != "client" {
				t.Fatalf("cut reason %q, want client", f.cutReason)
			}
			close(rel)
			rs.quiesce()
			st := rs.settledOnly()
			wantUsage75(t, st)
			if st.Charge == st.Hold {
				t.Fatal("charged at the hold")
			}
		})
	}
}

// A cut ends the client stream by aborting its connection: a transport
// error, never a clean [DONE] or an error event. The vendor is read to
// its end and settled.
func TestCutAbortsConnection(t *testing.T) {
	rs := newRelayServer(t)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(rs.key, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	if n := rs.s.CutWhere("app_removed", func(Parent) bool { return true }); n != 1 {
		t.Fatalf("CutWhere cut %d, want 1", n)
	}
	s.wantStreamAborted(t)
	close(rel)
	rs.quiesce()
	wantUsage75(t, rs.settledOnly())
}

// ---- token-bound deadlines (§4.2) ----

// Review Focus 2: token A admits stream 1 after token B was minted; at A's
// expiry stream 1's connection aborts while stream 2, admitted by B, goes
// on. Stream 1's vendor is read to its end and settled on its figures.
func TestTokenExpiryCutsStream(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","token_ttl":60}`)
	rs.clock.Advance(10 * time.Second)
	b := rs.renew(rs.key, g.Grant) // B lives 900 s; A has 50 s left
	rel1, rel2 := make(chan struct{}), make(chan struct{})

	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel1})
	s1 := rs.startStream(g.Token, streamBody(true))
	s1.next(t)
	recv(t, rs.fake.Gated(), "stream 1's gate")
	f1 := rs.onlyFlight()
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel2})
	s2 := rs.startStream(b.Token, streamBody(true))
	s2.next(t)
	recv(t, rs.fake.Gated(), "stream 2's gate")
	f2 := rs.otherFlight(f1)
	mark := s1.c.read.Load()

	rs.clock.Advance(50*time.Second - time.Nanosecond)
	if cutNow(f1) {
		t.Fatal("stream 1 cut before its token expired")
	}
	rs.clock.Advance(time.Nanosecond) // A's expiry
	if !cutNow(f1) {
		t.Fatalf("stream 1 not cut at its token's expiry; its deadline is %v", f1.deadline)
	}
	s1.wantStreamAborted(t)
	if f1.cutReason != "deadline" || cutNow(f2) {
		t.Fatalf("stream 1 cut %q, stream 2 cut %v: want only stream 1, at its deadline", f1.cutReason, cutNow(f2))
	}
	if got := s1.c.read.Load(); got != mark {
		t.Fatalf("stream 1's client read %d bytes after its token expired", got-mark)
	}
	close(rel2)
	s2.wantCleanEnd(t)
	close(rel1)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f1))
	wantUsage75(t, rs.settledFor(f2))
}

// A third mint retires the oldest live token, and that token's streams are
// cut before the 201: only A's.
func TestRetirementCutsStream(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1"}`)
	b := rs.renew(rs.key, g.Grant)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s1 := rs.startStream(g.Token, streamBody(true))
	s1.next(t)
	recv(t, rs.fake.Gated(), "stream 1's gate")
	f1 := rs.onlyFlight()
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s2 := rs.startStream(b.Token, streamBody(true))
	s2.next(t)
	recv(t, rs.fake.Gated(), "stream 2's gate")
	f2 := rs.otherFlight(f1)

	rs.renew(rs.key, g.Grant) // the third live token retires A
	if !cutNow(f1) || f1.cutReason != "retired" || cutNow(f2) {
		t.Fatalf("after the 201: stream 1 cut %v (%q), stream 2 cut %v; want only stream 1", cutNow(f1), f1.cutReason, cutNow(f2))
	}
	s1.wantStreamAborted(t)
	close(rel)
	s2.wantCleanEnd(t)
	rs.quiesce()
	wantUsage75(t, rs.settledFor(f1))
	wantUsage75(t, rs.settledFor(f2))
}

// Renewing the grant authorises later requests; it never extends one
// already running (§4.2): the stream's deadline stays its token's expiry.
func TestRenewalNeverExtends(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","token_ttl":60}`)
	exp, err := time.Parse(time.RFC3339Nano, g.TokenExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	rs.clock.Advance(30 * time.Second)
	rs.renew(rs.key, g.Grant)
	if !f.deadline.Equal(exp) {
		t.Fatalf("deadline %v after the renewal, want the admitting token's expiry %v", f.deadline, exp)
	}
	rs.clock.Advance(30*time.Second - time.Nanosecond)
	if cutNow(f) {
		t.Fatal("cut before the token expired")
	}
	rs.clock.Advance(time.Nanosecond)
	if !cutNow(f) {
		t.Fatalf("not cut at its deadline %v", f.deadline)
	}
	s.wantStreamAborted(t)
	if f.cutReason != "deadline" {
		t.Fatalf("cut reason %q, want deadline", f.cutReason)
	}
	close(rel)
	rs.quiesce()
	wantUsage75(t, rs.settledOnly())
}

// The grant's deadline ends its streams, whatever token admitted them.
func TestGrantDeadlineCutsStream(t *testing.T) {
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","expires_in":40}`)
	rs.clock.Advance(10 * time.Second)
	b := rs.renew(rs.key, g.Grant) // a fresh token, still bounded by the grant
	dl, err := time.Parse(time.RFC3339Nano, g.GrantExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(b.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	if !f.deadline.Equal(dl) {
		t.Fatalf("deadline %v, want the grant's %v", f.deadline, dl)
	}
	rs.clock.Advance(30*time.Second - time.Nanosecond)
	if cutNow(f) {
		t.Fatal("cut before the grant's deadline")
	}
	rs.clock.Advance(time.Nanosecond)
	if !cutNow(f) {
		t.Fatalf("not cut at its deadline %v", f.deadline)
	}
	s.wantStreamAborted(t)
	if f.cutReason != "deadline" {
		t.Fatalf("cut reason %q, want deadline", f.cutReason)
	}
	close(rel)
	rs.quiesce()
	wantUsage75(t, rs.settledOnly())
}

// Review Focus 2: with the deadline timer disabled the writer alone
// refuses: the first write at or past the deadline returns errCut before
// the connection is touched, and the client receives nothing more.
func TestWriterRefusesAfterDeadline(t *testing.T) {
	rs := newRelayServer(t, relayHooks(&hooks{noDeadlineTimer: true}))
	g := rs.mint(rs.key, `{"cap":"1","token_ttl":60}`)
	rel := make(chan struct{})
	rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	s := rs.startStream(g.Token, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	conn := rs.conns.conn(t, 0)
	mark, tries := s.c.read.Load(), conn.attempts.Load()

	rs.clock.Advance(60 * time.Second) // exactly the token's expiry
	if cutNow(f) {
		t.Fatal("cut by a timer; this test runs without one")
	}
	close(rel) // chunk 2 arrives at the writer past the deadline
	s.wantStreamAborted(t)
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "deadline" {
		t.Fatalf("cut reason %q, want deadline", f.cutReason)
	}
	if got := s.c.read.Load(); got != mark {
		t.Fatalf("the client read %d bytes past the deadline", got-mark)
	}
	if got := conn.attempts.Load(); got != tries {
		t.Fatalf("%d writes reached the connection past the deadline, want none: the writer refuses first", got-tries)
	}
	rs.quiesce()
	wantUsage75(t, rs.settledOnly())
}

// revokeTimed sends DELETE for grant and returns its answer, failing the
// test if no answer comes within bound.
func (rs *relayServer) revokeTimed(grant string, bound time.Duration) (int, []byte) {
	rs.t.Helper()
	type answer struct {
		code int
		body []byte
	}
	ch := make(chan answer, 1)
	go func() {
		w := rs.doBody(http.MethodDelete, "/carlos/v1/grants/"+grant, rs.key, "")
		ch <- answer{w.Code, w.Body.Bytes()}
	}()
	select {
	case a := <-ch:
		return a.code, a.body
	case <-time.After(bound):
		rs.t.Fatalf("DELETE did not answer within %v", bound)
		return 0, nil
	}
}

// revokeBound is how long a DELETE may take with a write blocked:
// writeTimeout, the most a cut waits for a write in progress (reading 7),
// plus 2 s of slack for the store's commit on a slow runner. A write with
// no deadline never ends, so its DELETE never answers.
func revokeBound() time.Duration { return writeTimeout + 2*time.Second }

// lowerWriteTimeout sets writeTimeout to d for the test (F10).
func lowerWriteTimeout(t *testing.T, d time.Duration) {
	old := writeTimeout
	writeTimeout = d
	t.Cleanup(func() { writeTimeout = old })
}

// Review Focus 1: a client whose reader is paused, so a write blocks
// mid-stream, when DELETE runs. The DELETE answers within writeTimeout,
// and from its answer on no byte reaches the client's connection, even
// once the client reads again. The request settles on the vendor's
// figures. A revoke whose commit fails cuts the same way before its 503.
func TestRevokeNoByteAfterAck(t *testing.T) {
	lowerWriteTimeout(t, 500*time.Millisecond)
	for _, commitFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "commit fails"}[commitFails], func(t *testing.T) {
			rs := newRelayServer(t)
			g := rs.mint(rs.key, `{"cap":"1"}`)
			rel := make(chan struct{})
			rs.fake.Push(vendortest.Script{Chunks: []string{"one", "two", "three"}, Gate: 1, Release: rel})
			s := rs.startStream(g.Token, streamBody(true))
			s.next(t)
			recv(t, rs.fake.Gated(), "the gate")
			f := rs.onlyFlight()
			conn := rs.conns.conn(t, 0)
			conn.stall()
			close(rel)
			recv(t, conn.blocked, "a write blocked on the paused client")

			if commitFails {
				rs.ledger.fail("RevokeGrant", errBoom)
			}
			code, body := rs.revokeTimed(g.Grant, revokeBound())
			mark := conn.written.Load()
			if commitFails {
				if code != http.StatusServiceUnavailable || !strings.Contains(string(body), wire.MsgRevokeNotSaved.Text) {
					t.Fatalf("DELETE: %d %s, want 503 revoke_not_saved", code, body)
				}
			} else if code != http.StatusOK {
				t.Fatalf("DELETE: %d %s, want 200", code, body)
			}
			if !cutNow(f) || f.cutReason != "revoke" {
				t.Fatalf("flight cut %v (%q), want cut by the revoke", cutNow(f), f.cutReason)
			}

			conn.unstall() // the client reads again
			s.wantStreamAborted(t)
			rs.quiesce()
			if got := conn.written.Load(); got != mark {
				t.Fatalf("%d bytes reached the client's connection after the DELETE answered", got-mark)
			}
			if got := s.c.read.Load(); got != mark {
				t.Fatalf("the client read %d bytes, the connection carried %d at the answer", got, mark)
			}
			wantUsage75(t, rs.settledOnly())
		})
	}
}

// ---- the pump's limits (§8.6) ----

// No 2xx within FirstByte: the vendor request is cancelled and the client
// gets 503 vendor_refused, charged nothing.
func TestFirstByteTimeout(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: make(chan struct{})})
	ch := make(chan response, 1)
	go func() { ch <- rs.post(rs.key, streamBody(true)) }()
	recv(t, rs.fake.Gated(), "the gated request")
	rs.clock.advanceTo(t, DefaultFirstByte)
	wantRefusal(t, recv(t, ch, "the response"), refusal(wire.MsgVendorRefused, wire.DefaultRetryAfter))
	rs.quiesce()
	if st := rs.settledOnly(); st.Reason != store.ReasonVendorRefused || st.Charge != 0 || !st.FirstByteAt.IsZero() {
		t.Fatalf("settled %s charge %d first byte %v, want vendor_refused 0 with none", st.Reason, st.Charge, st.FirstByteAt)
	}
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}

// No vendor byte for IdleGap after the first: the client is cut (its
// connection aborted, no error event), upstream is cancelled, and the
// request is charged at the hold, idle (§8.5 ruling).
func TestIdleGapAtHold(t *testing.T) {
	rs := newRelayServer(t)
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})}) // never released: only the idle cut ends it
	s := rs.startStream(rs.key, streamBody(true))
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	rs.clock.advanceTo(t, DefaultIdleGap)
	s.wantStreamAborted(t)
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "idle" {
		t.Fatalf("cut reason %q, want idle", f.cutReason)
	}
	rs.quiesce()
	wantAtHold(t, rs.settledOnly(), store.ReasonIdle)
}

// start + MaxStream: the client is cut, upstream cancelled, and the
// request charged at the hold, max_stream. MaxStream is set under the idle
// gap, and the flight's deadline a second after the pump's bound, so the
// pump's own timer does it.
func TestMaxStreamCancelsAtHold(t *testing.T) {
	const maxStream = 90 * time.Second
	h := &hooks{}
	p := newPause(t)
	h.beforeRegister = p.hook
	rs := newRelayServer(t, relayHooks(h), relayConfig(func(c *Config) { c.MaxStream = maxStream }))
	rs.fake.Push(vendortest.Script{Gate: 1, Release: make(chan struct{})})
	s := rs.startStream(rs.key, streamBody(true))
	p.reached(t)
	rs.clock.Advance(time.Second) // admission began a second ago
	p.let()
	s.next(t)
	recv(t, rs.fake.Gated(), "the gate")
	f := rs.onlyFlight()
	rs.clock.advanceTo(t, maxStream-time.Second)
	s.wantStreamAborted(t)
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "max_stream" {
		t.Fatalf("cut reason %q, want max_stream", f.cutReason)
	}
	rs.quiesce()
	wantAtHold(t, rs.settledOnly(), store.ReasonMaxStream)
}

// Eight streams on one grant and a revoke, under -race: every stream is
// cut, no flight remains, and every hold settles on its vendor figures.
func TestConcurrentStreamsOneGrant(t *testing.T) {
	const n = 8
	rs := newRelayServer(t)
	g := rs.mint(rs.key, `{"cap":"1","max_inflight":8}`)
	rel := make(chan struct{})
	for range n {
		rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
	}
	streams := make([]*stream, n)
	for i := range streams {
		streams[i] = rs.startStream(g.Token, streamBody(i%2 == 0))
	}
	for i := range n {
		recv(t, rs.fake.Gated(), "a gated stream")
		streams[i].next(t)
	}
	code, body := rs.revokeTimed(g.Grant, 5*time.Second)
	var rv revokeResponse
	if err := json.Unmarshal(body, &rv); err != nil || code != http.StatusOK || rv.Cut != n {
		t.Fatalf("DELETE: %d %s, want 200 with cut %d", code, body, n)
	}
	for _, s := range streams {
		s.wantStreamAborted(t)
	}
	close(rel)
	rs.quiesce()
	all := rs.settlements()
	if len(all) != n {
		t.Fatalf("%d settlements, want %d", len(all), n)
	}
	for _, st := range all {
		wantUsage75(t, st)
	}
}
