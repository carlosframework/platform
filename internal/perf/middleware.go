package perf

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Options configures Middleware. The zero value is usable.
type Options struct {
	// Screen names a request for grouping. Nil uses the pattern the
	// ServeMux matched (r.Pattern), or "unmatched". Whatever it returns
	// lands in log lines: never return anything taken from the path.
	Screen func(*http.Request) string
	// Skip leaves a request unmeasured. Nil skips /healthz only: a
	// probe would crowd real pages out of the ring.
	Skip func(*http.Request) bool
	// Logger receives the over-budget warnings and the lost-route
	// warning. Nil is slog.Default().
	Logger *slog.Logger
}

// Middleware measures every request next serves that opts.Skip does
// not skip, recording into c, and judges it against WarmBudget,
// ColdBudget or WriteBudget (see the package comment). Each measured
// response carries one Server-Timing header: app (time to first byte),
// then each span that ended before the first byte, by name.
//
// The request body is wrapped so its reads are timed: a write's budget
// runs from the read that finished the body. The wrapper is a plain
// io.ReadCloser, so nothing type-asserts the body underneath.
//
// Mount it directly around the mux: it reads the matched pattern back
// from the request it passed down, so middleware between the two that
// copies the request hides the route (and is warned about, once).
func Middleware(c *Recorder, opts Options) func(http.Handler) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Skip == nil {
		opts.Skip = defaultSkip
	}
	screenIsDefault := opts.Screen == nil
	if screenIsDefault {
		opts.Screen = defaultScreen
	}
	// lostRoute is the one warning that a request was served but its
	// route pattern never reached the middleware. Once, because it is a
	// wiring mistake, not an event.
	lostRoute := &sync.Once{}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if opts.Skip(r) {
				next.ServeHTTP(w, r)
				return
			}
			q, r2 := begin(c, w, r, &opts)
			defer q.finish(r2, screenIsDefault, lostRoute)
			next.ServeHTTP(q, r2)
		})
	}
}

func defaultSkip(r *http.Request) bool { return r.URL.Path == "/healthz" }

// isWrite is whether method has the write budget.
func isWrite(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func defaultScreen(r *http.Request) string {
	// A CONNECT is the one request ServeMux answers with a redirect
	// whose Pattern is the concrete destination path rather than a
	// registered pattern, token and all. No console page is a CONNECT,
	// so it is never named.
	if r.Pattern != "" && r.Method != http.MethodConnect {
		return r.Pattern
	}
	return "unmatched"
}

// method folds anything that is not a standard method into OTHER, so a
// client inventing methods cannot mint unbounded groups.
func method(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT":
		return m
	}
	return "OTHER"
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

type contextKey struct{}

// writer is the ResponseWriter wrapper and the request's measuring
// state: it stamps the first byte, adds Server-Timing before the
// headers go, and keeps Flush, Hijack and Unwrap working through it.
//
// It edits one header, once: Server-Timing, added to the real header
// map in commit, before the real WriteHeader. Nothing else is written
// to the map, and nothing after the headers have gone (that would be a
// trailer).
type writer struct {
	http.ResponseWriter
	recorder *Recorder
	opts     *Options
	start    time.Time

	mu        sync.Mutex
	sample    Sample
	committed bool
	// done is set once the sample is handed to the recorder. After it
	// a span or a call changes nothing: the sample is the recorder's.
	done bool
	// cold is set by an outbound call made before the first byte: the
	// read was not served from memory alone.
	cold bool

	// The request body's reads before the first byte: bodyLen is its
	// Content-Length (-1 unknown), bodyN the bytes read so far, bodyAt
	// the last read's time, and bodyEnded whether that read reached the
	// end, after which bodyAt stays.
	bodyLen   int64
	bodyN     int64
	bodyAt    time.Time
	bodyEnded bool
}

func begin(c *Recorder, w http.ResponseWriter, r *http.Request, opts *Options) (*writer, *http.Request) {
	start := c.now()
	s := Sample{At: start.UTC(), Method: method(r.Method)}
	q := &writer{ResponseWriter: w, recorder: c, opts: opts, start: start, sample: s, bodyLen: r.ContentLength}
	r2 := r.WithContext(context.WithValue(r.Context(), contextKey{}, q))
	if r.Body != nil && r.Body != http.NoBody {
		r2.Body = &bodyReader{ReadCloser: r.Body, q: q}
	}
	// A mux outside this one may already have set Pattern. Cleared on
	// this copy, so the pattern read back is the inner mux's or
	// nothing: an inherited pattern would group every route under it
	// when middleware between here and the mux copies the request, and
	// the lost-route warning could never fire.
	r2.Pattern = ""
	return q, r2
}

func fromContext(ctx context.Context) *writer {
	q, _ := ctx.Value(contextKey{}).(*writer)
	return q
}

// Started is when the middleware began measuring the request: what a
// handler holding part of its page to a latency budget counts from. ok is
// false on a request the middleware did not measure.
func Started(ctx context.Context) (t time.Time, ok bool) {
	if q := fromContext(ctx); q != nil {
		return q.start, true
	}
	return time.Time{}, false
}

// Span starts timing one named part of the request's work and returns
// the func that ends it; call it with defer. Spans of the same name add
// up, so a loop of queries is one "db" span. Each name becomes a
// Server-Timing metric, so keep names to a few fixed words ("db",
// "render"), never a value. A span that ends after the first byte
// counts in the sample but misses the header, which has gone; one that
// ends after the handler returned counts nowhere. A no-op on a request
// the middleware did not measure.
func Span(r *http.Request, name string) func() { return SpanContext(r.Context(), name) }

// SpanContext is Span for code that holds the request's context rather
// than the request.
func SpanContext(ctx context.Context, name string) func() {
	if q := fromContext(ctx); q != nil {
		return q.span(name)
	}
	return func() {}
}

// SpanFor is Span for code that holds only the ResponseWriter, perhaps
// wrapped by other middleware: it finds the measuring writer by
// following Unwrap. A no-op when there is none.
func SpanFor(w http.ResponseWriter, name string) func() {
	// Bounded, so a wrapper that unwraps to itself cannot hang a request.
	for i := 0; w != nil && i < 64; i++ {
		if q, ok := w.(*writer); ok {
			return q.span(name)
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = u.Unwrap()
	}
	return func() {}
}

// span starts a span and returns its end, which adds the elapsed time
// once however often it is called.
func (q *writer) span(name string) func() {
	start := q.recorder.now()
	var once sync.Once
	return func() {
		once.Do(func() {
			d := ms(q.since(start))
			q.mu.Lock()
			defer q.mu.Unlock()
			if q.done {
				return
			}
			if q.sample.Spans == nil {
				q.sample.Spans = map[string]float64{}
			}
			q.sample.Spans[name] += d
		})
	}
}

// since is the time from t to now on the recorder's clock.
func (q *writer) since(t time.Time) time.Duration { return q.recorder.now().Sub(t) }

// call counts one outbound request named name on the request, and
// reports whether it did. It does not once the sample has been handed
// to the recorder: the call is then the request's detached work, not
// the request, and the caller counts it as background. The check and
// the count are one step under q.mu, the lock finish hands the sample
// over under, so a call is counted exactly once, in one place or the
// other.
func (q *writer) call(name string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.done {
		return false
	}
	if !q.committed {
		q.cold = true
	}
	if q.sample.Calls == nil {
		q.sample.Calls = map[string]int{}
	}
	q.sample.Calls[name]++
	return true
}

func (q *writer) WriteHeader(status int) {
	// 1xx other than 101 are informational: more headers follow, and
	// the real response has not started.
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		q.ResponseWriter.WriteHeader(status)
		return
	}
	if q.commit(status) {
		q.ResponseWriter.WriteHeader(status)
	}
}

// commit stamps the first byte and writes Server-Timing while headers
// can still change. It reports whether this call was the first.
func (q *writer) commit(status int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.committed {
		return false
	}
	q.committed = true
	q.sample.Status = status
	q.sample.TTFB = ms(q.since(q.start))
	q.stampBody()
	names := make([]string, 0, len(q.sample.Spans))
	for name := range q.sample.Spans {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "app;dur=%.3f", q.sample.TTFB)
	for _, name := range names {
		fmt.Fprintf(&b, ", %s;dur=%.3f", name, q.sample.Spans[name])
	}
	q.Header().Add("Server-Timing", b.String())
	return true
}

func (q *writer) Write(b []byte) (int, error) {
	q.commit(http.StatusOK)
	return q.ResponseWriter.Write(b)
}

// stampBody puts the body's last read before the first byte into the
// sample. q.mu is held, and the first byte has just been stamped.
func (q *writer) stampBody() {
	if !q.bodyAt.IsZero() {
		q.sample.BodyRead = ms(q.bodyAt.Sub(q.start))
	}
}

// bodyRead notes one read of the request body that returned n bytes and
// err. Reads after the first byte, or after the body ended, change
// nothing: the write's budget is judged up to its first byte.
func (q *writer) bodyRead(n int, err error) {
	if n == 0 && err == nil {
		return
	}
	now := q.recorder.now()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.committed || q.bodyEnded {
		return
	}
	q.bodyN += int64(n)
	q.bodyAt = now
	if err != nil || (q.bodyLen >= 0 && q.bodyN >= q.bodyLen) {
		q.bodyEnded = true
	}
}

// bodyReader times the request body's reads for its writer. Read only:
// io.Copy then reads it through Read, and a handler that type-asserts
// the body finds nothing it would have found on the bare one either.
type bodyReader struct {
	io.ReadCloser
	q *writer
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.q.bodyRead(n, err)
	return n, err
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (q *writer) Unwrap() http.ResponseWriter { return q.ResponseWriter }

func (q *writer) Flush() { _ = q.FlushError() }

// FlushError commits first: a stream's first flush is its first byte,
// which is why a fast-starting stream passes its budget however long
// it then runs.
func (q *writer) FlushError() error {
	q.commit(http.StatusOK)
	return http.NewResponseController(q.ResponseWriter).Flush()
}

// Hijack hands the connection over; nothing may be written after, so
// the sample is closed as a 101 without touching headers.
func (q *writer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(q.ResponseWriter).Hijack()
	if err == nil {
		q.mu.Lock()
		if !q.committed {
			q.committed = true
			q.sample.Status = http.StatusSwitchingProtocols
			q.sample.TTFB = ms(q.since(q.start))
			q.stampBody()
		}
		q.mu.Unlock()
	}
	return conn, rw, err
}

// finish records the sample. A panic is recorded as a 500 and then
// re-raised untouched: the recovery above this middleware owns the
// response, and measuring must never change what a failure looks like.
func (q *writer) finish(r *http.Request, screenIsDefault bool, lostRoute *sync.Once) {
	p := recover()
	q.mu.Lock()
	committed := q.committed
	if p != nil {
		// A 500 whenever the handler panicked, even after its headers
		// went: a page cut off mid-body failed, whatever status it
		// promised. Only the sample changes; the headers already sent,
		// and the first-byte time they were stamped with, stay.
		q.sample.Status = http.StatusInternalServerError
		if !committed {
			q.committed = true
			q.sample.TTFB = ms(q.since(q.start))
			q.stampBody()
		}
	}
	q.mu.Unlock()
	if !committed && p == nil {
		q.WriteHeader(http.StatusOK)
	}
	// Outside the lock: Screen is the caller's code.
	screen := q.opts.Screen(r)
	q.mu.Lock()
	q.sample.Screen = screen
	// A request that was served (not a 404 or 405, which match no
	// route) yet reached here with no pattern had its pattern set on a
	// copy: middleware between this and the mux called r.WithContext.
	// Every route would then read as one "unmatched" group, so say so,
	// once, rather than let the numbers mislead quietly.
	lost := screenIsDefault && r.Pattern == "" &&
		q.sample.Status != http.StatusNotFound && q.sample.Status != http.StatusMethodNotAllowed
	q.sample.Total = ms(q.since(q.start))
	q.judge()
	// Handed over once. From here the sample is the recorder's (add
	// keeps its own copy of the maps), and done turns every later span
	// and call into a no-op.
	s := q.sample
	q.sample = Sample{}
	q.done = true
	q.mu.Unlock()
	if lost {
		lostRoute.Do(func() {
			q.opts.Logger.Warn("perf: a request was served but its route pattern never reached perf.Middleware; " +
				"mount it directly around the mux, or every route groups as \"unmatched\"")
		})
	}
	q.recorder.add(s, q.opts.Logger)
	if p != nil {
		panic(p)
	}
}

// judge classes the sample and sets its judged time, budget and verdict.
// q.mu is held, and the first byte has been stamped.
func (q *writer) judge() {
	s := &q.sample
	s.Latency = s.TTFB
	switch {
	case s.Method == http.MethodGet || s.Method == http.MethodHead:
		s.Class, s.Budget = ClassWarm, ms(WarmBudget)
		if q.cold {
			s.Class, s.Budget = ClassCold, ms(ColdBudget)
		}
	case isWrite(s.Method):
		s.Class, s.Budget = ClassWrite, ms(WriteBudget)
		s.Latency = max(0, s.TTFB-s.BodyRead)
	}
	s.Over = s.Budget > 0 && s.Latency > s.Budget
}

// Counter receives the outbound requests TimeDoer sees on a context that
// carries it (WithCounter) when no measured request owns that context: a
// background job's run, so its requests are charged to the job rather
// than to the recorder's background counts. CountCall is called from the
// goroutine making the request, so it must be safe for concurrent use.
type Counter interface {
	CountCall(name string)
}

type counterKey struct{}

// WithCounter returns ctx carrying k. A measured request on a context
// derived from it still counts its own calls; k gets the rest.
func WithCounter(ctx context.Context, k Counter) context.Context {
	return context.WithValue(ctx, counterKey{}, k)
}

func counterFrom(ctx context.Context) Counter {
	k, _ := ctx.Value(counterKey{}).(Counter)
	return k
}

// Doer is the one method of *http.Client that outbound calls use.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// TimeDoer wraps d so that each Do is one span named name and one count
// in Calls[name] on the measured request the outgoing request's context
// belongs to. On a context no measured request owns it counts into the
// Counter the context carries (WithCounter), else into c's background
// counts (a nil c drops the count). So does a call made on a measured
// request's context after that request finished, by work it detached
// (context.WithoutCancel keeps the request's values): the recorded
// sample never changes, and the call is still counted somewhere.
// Counting is at the HTTP boundary, so every page of a paginated listing
// is one count.
//
// The span stays open until the response body reaches EOF or is closed,
// whichever comes first, so a prompt header followed by a slow body is
// charged to name. A Do that fails ends the span at once. A nil d is
// http.DefaultClient.
func TimeDoer(d Doer, name string, c *Recorder) Doer {
	if d == nil {
		d = http.DefaultClient
	}
	return &timedDoer{d: d, name: name, c: c}
}

type timedDoer struct {
	d    Doer
	name string
	c    *Recorder
}

func (t *timedDoer) Do(req *http.Request) (*http.Response, error) {
	q := fromContext(req.Context())
	if q == nil || !q.call(t.name) {
		if k := counterFrom(req.Context()); k != nil {
			k.CountCall(t.name)
		} else if t.c != nil {
			t.c.countBackground(t.name)
		}
		return t.d.Do(req)
	}
	end := q.span(t.name)
	resp, err := t.d.Do(req)
	if err != nil || resp == nil || resp.Body == nil || resp.Body == http.NoBody {
		end()
		return resp, err
	}
	body := &timedBody{ReadCloser: resp.Body, end: end}
	if w, ok := resp.Body.(io.Writer); ok {
		// A 101's body is the upgraded connection, read and written.
		resp.Body = &timedReadWriteBody{timedBody: body, w: w}
	} else {
		resp.Body = body
	}
	return resp, nil
}

// timedBody ends its span at the first EOF or Close. end is idempotent.
type timedBody struct {
	io.ReadCloser
	end func()
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.end()
	}
	return n, err
}

func (b *timedBody) Close() error {
	err := b.ReadCloser.Close()
	b.end()
	return err
}

type timedReadWriteBody struct {
	*timedBody
	w io.Writer
}

func (b *timedReadWriteBody) Write(p []byte) (int, error) { return b.w.Write(p) }
