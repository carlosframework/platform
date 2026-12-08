package inference

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// maxResponseBody bounds a non-streaming vendor body. Past it nothing is
// relayed: the vendor is read to the end and the request settles at the
// hold as a vendor failure (F30).
const maxResponseBody = 32 << 20

// firstByteWaits are the waits before each MarkFirstByte try: three tries,
// at 0, 100 and 200 ms (reading 2).
var firstByteWaits = [...]time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond}

// maxEvent bounds one vendor server-sent event: 1 MiB of joined data.
// Past it the stream is a vendor failure.
const maxEvent = 1 << 20

// doneEvent is the stream's clean end as the client receives it.
var doneEvent = []byte("data: [DONE]\n\n")

// reply is one whole response the pump hands the handler to write.
type reply struct {
	status int
	header http.Header
	body   []byte
}

// event is one thing the pump gives the handler to write: a whole
// response (a non-streaming body, or any answer before a stream's first
// event), or stream bytes, whole server-sent events. last marks the
// stream's end, [DONE] or the in-stream error; the handler returns once it
// is written.
type event struct {
	reply *reply
	data  []byte
	last  bool
}

// sink is the pump's end of the handler's channel. Once the handler has
// returned (f.done), or the client has had its one answer, it sends
// nothing more and the pump goes on reading the vendor ("The request
// lifecycle", Waiting).
type sink struct {
	ch   chan<- event
	f    *flight
	gone bool
}

// send hands ev to the handler, unless it has already returned.
func (k *sink) send(ev event) {
	if k.gone {
		return
	}
	select {
	case k.ch <- ev:
	case <-k.f.done:
		k.gone = true
	}
}

// stops are the gateway's reasons to stop reading, each set before the
// vendor request is cancelled: the request's maximum duration and the
// idle gap (the pump's timers), Drain's exit (exited), and a stream's time
// to first byte.
type stops struct {
	maxed, idled, exited atomic.Bool
	// first is a stream's answer race: answered once Send returned in
	// time, timedOut once FirstByte fired first. Whichever is set first
	// wins.
	first atomic.Int32
}

const (
	firstPending int32 = iota
	firstAnswered
	firstTimedOut
)

// errFirstByte is a stream whose vendor sent no 2xx within FirstByte.
var errFirstByte = errors.New("inference: no vendor answer within the first-byte limit")

// trailFor bounds the read of what a vendor still sends after a stream's
// [DONE], on the server clock. The outcome is settled by then; a vendor
// that keeps the connection open delays only this pump.
const trailFor = 2 * time.Second

// ending is how a pump's exchange ended: the settlement reason and, for
// usage, the vendor's figures; the vendor's request id; the reply for the
// client, nil when there is none to give (the flight was cut, or the
// reply or the stream already went); done, a stream that reached the
// vendor's [DONE], whose [DONE] the pump sends once it has selected; and
// the vendor's body, which the pump closes once it has settled.
type ending struct {
	reason   string
	usage    *store.Usage
	vendorID string
	reply    *reply
	done     bool
	body     io.ReadCloser
}

// relay is the handler's half of a held request: it starts the pump and
// waits ("The request lifecycle", Waiting) for the pump's events, a cut,
// the deadline (whose timer cuts) or the client leaving (a cut). Each
// event is written through the flight's writer, which is the one place
// the deadline is enforced: the timer only makes the cut prompt. A cut,
// or a write the writer refuses, aborts the connection with nothing more
// sent; a client gone returns. Either way the pump goes on: its context
// is the server's, never the request's.
func (s *Server) relay(r *http.Request, a *admitted) {
	f := a.f
	events := make(chan event)
	s.bg.Go(func() { s.pump(a, &sink{ch: events, f: f}) })
	if s.hooks == nil || !s.hooks.noDeadlineTimer {
		deadline := s.clock.AfterFunc(f.deadline.Sub(s.clock.Now()), func() { f.cut("deadline") })
		defer deadline.Stop()
	}
	for {
		select {
		case ev := <-events:
			if !s.deliver(f, ev) {
				panic(http.ErrAbortHandler)
			}
			if ev.reply != nil || ev.last {
				return
			}
		case <-f.cutCh:
			panic(http.ErrAbortHandler)
		case <-r.Context().Done():
			f.cut("client")
			return
		}
	}
}

// deliver writes ev through f's writer. A write the writer refuses (cut,
// at or past the deadline, no write deadline, or a failed write) cuts f,
// so the pump stops sending, and reports false: the caller aborts.
func (s *Server) deliver(f *flight, ev event) bool {
	var err error
	if ev.reply != nil {
		err = f.dw.Respond(ev.reply.status, ev.reply.header, ev.reply.body)
	} else {
		err = f.dw.Write(ev.data)
	}
	if err == nil {
		return true
	}
	reason := "write"
	if !s.clock.Now().Before(f.deadline) {
		reason = "deadline"
	}
	f.cut(reason)
	return false
}

// pump runs one held request's upstream to its end and settles it. Its
// context derives from s.life, not the client's request, so a client cut
// never cancels the vendor; it is bounded by start + MaxStream on the
// server clock. A non-streaming request is settled before its reply is
// handed over; a stream's events go to the handler as they come, and
// after its end, or a cut, the vendor is read to its end and settled.
// The settlement never waits for the client, and the flight stays
// registered, so cuttable, until the handler returns (P1-4).
func (s *Server) pump(a *admitted, k *sink) {
	id := a.hold.RequestID
	ctx, cancel := context.WithCancel(s.life)
	defer cancel()
	st := &stops{}
	limit := s.clock.AfterFunc(a.start.Add(s.cfg.MaxStream).Sub(s.clock.Now()), func() {
		st.maxed.Store(true)
		cancel()
	})
	defer limit.Stop()
	e := a.entry
	defer close(e.done)
	s.pumpsMu.Lock()
	e.cancel, e.st = cancel, st
	if e.o != nil {
		// Drain selected exit before the pump started: stop at once.
		st.exited.Store(true)
		cancel()
	}
	s.pumpsMu.Unlock()

	end := s.exchange(ctx, cancel, a, st, k)
	o := store.Outcome{RequestID: id, VendorRequestID: end.vendorID, Reason: end.reason, Usage: end.usage, At: s.clock.Now()}
	// D1: the outcome is selected the moment it is known, before anything
	// more is sent to the client or read from the vendor. An exit Drain
	// selected first is Drain's to settle: settled here too it could commit
	// after Drain gave up, half applying the drain (Fable r1 I2). Then the
	// pump's own ending lost, and the client, settled by Drain's exit, is
	// cut.
	sel, mine := s.choose(e, o)
	switch {
	case !mine:
		a.f.cut("exit")
		end.reply = nil
	case end.done:
		k.send(event{data: doneEvent, last: true}) // [DONE] before the settle
	}
	if mine {
		s.settle(s.life, sel)
	}
	s.closeBody(end, cancel)
	if end.reply != nil {
		k.send(event{reply: end.reply})
	}
}

// closeBody closes the vendor's body once the pump has settled. After a
// stream's [DONE] it first reads what the vendor still sends, at most
// trailFor, so the connection ends cleanly.
func (s *Server) closeBody(end ending, cancel context.CancelFunc) {
	if end.body == nil {
		return
	}
	if end.done {
		t := s.clock.AfterFunc(trailFor, cancel)
		_, _ = io.Copy(io.Discard, end.body)
		t.Stop()
	}
	_ = end.body.Close()
}

// exchange is the vendor call and its reading. A flight cut by the time
// the vendor would be dialled is never dialled (reading 20): it settles
// vendor_refused, charge 0. A refusal or no answer releases (reading 3).
// On a 2xx, MarkFirstByte is the barrier of reading 2: nothing is relayed
// until it commits, and if every try fails the client gets 503 and the
// vendor is still read to the end and settled.
func (s *Server) exchange(ctx context.Context, cancel context.CancelFunc, a *admitted, st *stops, k *sink) ending {
	id := a.hold.RequestID
	body, err := a.req.Upstream(a.alias.Model, a.maxTokens, a.req.ReasoningEffort, a.v.Caps())
	if err != nil {
		s.logf("inference: completion: request %s: upstream body: %v", id, err)
		r := errorResult(retryLater())
		return ending{reason: store.ReasonVendorRefused, reply: &r}
	}
	s.pause(func(h *hooks) func() { return h.beforeSend })
	if a.f.isCut() {
		return ending{reason: store.ReasonVendorRefused}
	}
	resp, err := s.send(ctx, cancel, a, body, st)
	if err != nil {
		return s.sendFailed(a, err, st)
	}
	marked := s.markFirstByte(ctx, id)
	if marked {
		s.pause(func(h *hooks) func() { return h.afterFirstByte })
	} else {
		r := errorResult(retryLater())
		k.send(event{reply: &r})
		k.gone = true // the client has its answer; the vendor is still read and settled
	}
	var end ending
	if a.req.Stream {
		idle := &idleReader{r: resp.Body, clock: s.clock, gap: s.cfg.IdleGap, fire: func() {
			st.idled.Store(true)
			cancel()
		}}
		end = s.readStream(a, idle, st, k)
	} else {
		end = s.readResponse(a, resp.Body, st)
	}
	if !marked {
		end.reply = nil
	}
	end.vendorID, end.body = resp.RequestID, resp.Body
	return end
}

// send makes the vendor call. A stream must have its 2xx within FirstByte
// (§8.6): past it the call is cancelled and refused, errFirstByte, even
// if the answer raced the timer in. A non-streaming body arrives whole,
// so only the request's maximum duration bounds its wait.
func (s *Server) send(ctx context.Context, cancel context.CancelFunc, a *admitted, body []byte, st *stops) (*vendor.Response, error) {
	if !a.req.Stream {
		return a.v.Send(ctx, vendor.Request{Body: body})
	}
	t := s.clock.AfterFunc(s.cfg.FirstByte, func() {
		if st.first.CompareAndSwap(firstPending, firstTimedOut) {
			cancel()
		}
	})
	resp, err := a.v.Send(ctx, vendor.Request{Body: body, Stream: true})
	t.Stop()
	if !st.first.CompareAndSwap(firstPending, firstAnswered) {
		if err == nil {
			_ = resp.Body.Close()
		}
		return nil, errFirstByte
	}
	return resp, err
}

// idleReader is a stream's vendor body under the idle gap (§8.6): a read
// that waits gap with no byte fires, which cancels the vendor request.
// The timer runs only while a read waits on the vendor, never while the
// pump waits on a slow client.
type idleReader struct {
	r     io.Reader
	clock clock
	gap   time.Duration
	fire  func()
}

func (ir *idleReader) Read(p []byte) (int, error) {
	t := ir.clock.AfterFunc(ir.gap, ir.fire)
	n, err := ir.r.Read(p)
	t.Stop()
	return n, err
}

// readStream relays a vendor event stream (§8.4, §8.5). Each event is
// rewritten (the alias as model; usage stripped unless the client asked)
// and handed to the handler; the last usage seen is kept. At the vendor's
// [DONE] it returns at once, done: the request settles on the vendor's
// figures, or at the hold without any (no_usage), and the pump selects
// that before it sends the client [DONE] and reads the vendor to its end
// (D1). A vendor error event, a malformed event, unusable figures
// or a read failure is vendor_error at the hold, and the client gets the
// in-stream error and a clean close. When the gateway stops the read
// itself (max_stream, idle, exit) the client is cut instead: a cut sends
// nothing. A cut client gets nothing more, and the stream is still read.
func (s *Server) readStream(a *admitted, body io.Reader, st *stops, k *sink) ending {
	id := a.hold.RequestID
	sr := wire.NewSSEReader(body, maxEvent)
	rw := wire.StreamRewriter{Alias: a.alias.Name, ClientUsage: a.req.ClientUsage}
	var usage *store.Usage
	for {
		data, err := sr.Next()
		if err != nil {
			if reason, ok := s.stopped(a, st); ok {
				return ending{reason: reason}
			}
			// The reader's error can quote vendor bytes: never logged.
			s.logf("inference: completion: request %s: vendor stream ended before [DONE]", id)
			return streamFailed(k)
		}
		if string(data) == "[DONE]" {
			if usage == nil {
				return ending{reason: store.ReasonNoUsage, done: true}
			}
			return ending{reason: store.ReasonUsage, usage: usage, done: true}
		}
		out, u, err := rw.Event(data)
		if err != nil {
			s.logf("inference: completion: request %s: vendor stream event unusable: %v", id, err)
			return streamFailed(k)
		}
		if u != nil {
			su, err := storeUsage(*u, a.hold.Price)
			if err != nil {
				s.logf("inference: completion: request %s: vendor usage unusable: %v", id, err)
				return streamFailed(k)
			}
			usage = &su
		}
		if out != nil {
			k.send(event{data: sseEvent(out)})
		}
	}
}

// streamFailed is a vendor failure after the stream's first byte:
// vendor_error at the hold, and the client, its 200 already sent, gets the
// in-stream error event and a clean close (§2.3).
func streamFailed(k *sink) ending {
	k.send(event{data: wire.StreamError(wire.MsgStreamVendorError.Err("")), last: true})
	return ending{reason: store.ReasonVendorError}
}

// sseEvent frames one event's data for the client.
func sseEvent(data []byte) []byte {
	b := make([]byte, 0, len("data: ")+len(data)+2)
	b = append(b, "data: "...)
	b = append(b, data...)
	return append(b, "\n\n"...)
}

// retryLater is 503 service_unavailable.retry with Retry-After 5.
func retryLater() wire.Error {
	e := wire.MsgRetry.Err("")
	e.RetryAfter = retryHold
	return e
}

// markFirstByte commits the hold's first byte, trying three times on the
// server clock. false means every try failed, or ctx ended first.
func (s *Server) markFirstByte(ctx context.Context, id string) bool {
	for _, wait := range firstByteWaits {
		if wait > 0 && !s.wait(ctx, wait) {
			return false
		}
		err := s.ledger.MarkFirstByte(ctx, id, s.clock.Now())
		if err == nil {
			return true
		}
		s.logf("inference: completion: request %s: first byte not saved: %v", id, err)
	}
	return false
}

// wait sleeps d on the server clock; false if ctx ends first.
func (s *Server) wait(ctx context.Context, d time.Duration) bool {
	ch := make(chan struct{})
	t := s.clock.AfterFunc(d, func() { close(ch) })
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// stopped is the gateway stopping the read itself (§8.5): the request's
// maximum duration or a stream's idle gap, which charge at the hold, or
// exit (Drain cancelled this upstream, or the server's lifetime ended),
// which charges at the hold past the first byte and releases before it
// (the store resolves exit on the hold's first byte: F25, Paul
// 2026-12-08). Either way there is no reply to give, so the client is cut:
// a cut sends nothing, and without it the handler would wait on a reply
// that never comes.
func (s *Server) stopped(a *admitted, st *stops) (string, bool) {
	if st.maxed.Load() {
		a.f.cut("max_stream")
		return store.ReasonMaxStream, true
	}
	if st.idled.Load() {
		a.f.cut("idle")
		return store.ReasonIdle, true
	}
	if st.exited.Load() || s.life.Err() != nil {
		a.f.cut("exit")
		return store.ReasonExit, true
	}
	return "", false
}

// sendFailed is a vendor that refused or never answered, before any byte
// (reading 3): vendor_refused, charge 0. A 400 or 422 is our 400, naming
// the vendor's param only when it is a top-level field the gateway
// forwards; anything else is 503 with the vendor's Retry-After, else 5 s.
//
// A stream with no 2xx within FirstByte is the same refusal, 503
// vendor_refused (errFirstByte).
//
// The vendor's own refusal stands even when one of the gateway's stops
// raced it in (Astra final 7): the vendor answered non-2xx, so the hold is
// released. Only a call with no answer is the gateway's stop, at the hold.
func (s *Server) sendFailed(a *admitted, err error, st *stops) ending {
	var ref *vendor.RefusedError
	refused := errors.As(err, &ref)
	if !refused {
		if reason, ok := s.stopped(a, st); ok {
			return ending{reason: reason}
		}
	}
	var e wire.Error
	switch {
	case refused && (ref.Status == http.StatusBadRequest || ref.Status == http.StatusUnprocessableEntity):
		param := ""
		if wire.ForwardedField(ref.Param) {
			param = ref.Param
		}
		e = wire.MsgVendorRejected.Err(param)
	case refused:
		e = wire.MsgVendorRefused.Err("")
		e.RetryAfter = ref.RetryAfter
	default:
		e = wire.MsgVendorRefused.Err("")
	}
	if e.Status == http.StatusServiceUnavailable && e.RetryAfter <= 0 {
		e.RetryAfter = wire.DefaultRetryAfter
	}
	s.logf("inference: completion: request %s: vendor refused: %v", a.hold.RequestID, err)
	r := errorResult(e)
	return ending{reason: store.ReasonVendorRefused, reply: &r}
}

// readResponse reads a non-streaming body, at most maxResponseBody, and
// rewrites it: usage settles on the vendor's figures, a body without usage
// at the hold (no_usage), and a read failure, an oversize or unusable body
// or figures that cannot be charged at the hold as a vendor failure,
// answered 502 (readings 2 and 5).
func (s *Server) readResponse(a *admitted, body io.Reader, st *stops) ending {
	id := a.hold.RequestID
	b, err := io.ReadAll(io.LimitReader(body, maxResponseBody+1))
	if err == nil && len(b) > maxResponseBody {
		b = nil
		n, derr := io.Copy(io.Discard, body) // read to the end (F30)
		s.logf("inference: completion: request %s: vendor body over %d bytes (%d more read, end: %v)", id, maxResponseBody, n, derr)
		return vendorFailed()
	}
	if err != nil {
		if reason, ok := s.stopped(a, st); ok {
			return ending{reason: reason}
		}
		s.logf("inference: completion: request %s: vendor body read failed", id)
		return vendorFailed()
	}
	out, wu, err := wire.RewriteResponse(b, a.alias.Name)
	if err != nil {
		s.logf("inference: completion: request %s: vendor body unusable: %v", id, err)
		return vendorFailed()
	}
	r := reply{status: http.StatusOK, header: http.Header{"Content-Type": {"application/json"}}, body: out}
	if wu == nil {
		return ending{reason: store.ReasonNoUsage, reply: &r}
	}
	u, err := storeUsage(*wu, a.hold.Price)
	if err != nil {
		s.logf("inference: completion: request %s: vendor usage unusable: %v", id, err)
		return vendorFailed()
	}
	return ending{reason: store.ReasonUsage, usage: &u, reply: &r}
}

// vendorFailed is a vendor failure after the first byte: vendor_error at
// the hold, 502 (reading 5).
func vendorFailed() ending {
	r := errorResult(wire.MsgVendorError.Err(""))
	return ending{reason: store.ReasonVendorError, reply: &r}
}

// storeUsage is the pump's one conversion from the vendor's usage to the
// store's (F21). Figures the store could not charge are refused here,
// before Settle: negative counts, cached above prompt, reasoning above
// completion, or a charge past what a Micro holds. Otherwise a usage
// settlement would fail at the store on every retry, forever (Task 4).
func storeUsage(u wire.Usage, p store.PriceSnapshot) (store.Usage, error) {
	if u.Prompt < 0 || u.Cached < 0 || u.Completion < 0 || u.Reasoning < 0 {
		return store.Usage{}, errors.New("inference: vendor usage: negative token count")
	}
	if u.Cached > u.Prompt || u.Reasoning > u.Completion {
		return store.Usage{}, errors.New("inference: vendor usage: a detail count exceeds its total")
	}
	su := store.Usage{Input: u.Prompt, CachedInput: u.Cached, Output: u.Completion, Reasoning: u.Reasoning}
	if _, _, err := store.Charge(p, su); err != nil {
		return store.Usage{}, fmt.Errorf("inference: vendor usage: %w", err)
	}
	return su, nil
}

// errorResult is e as a whole response: wire.WriteError's status, headers
// (Retry-After included) and envelope, captured for a flight's writer.
func errorResult(e wire.Error) reply {
	c := captured{header: http.Header{}}
	wire.WriteError(&c, e)
	return reply{status: c.status, header: c.header, body: c.body.Bytes()}
}

// captured is a ResponseWriter that keeps what is written.
type captured struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captured) Header() http.Header         { return c.header }
func (c *captured) WriteHeader(status int)      { c.status = status }
func (c *captured) Write(p []byte) (int, error) { return c.body.Write(p) }
