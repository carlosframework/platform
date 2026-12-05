package edge

import (
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// Edge-held event streams (spec 2026-10-28-edge-held-streams-design.md §3.3,
// §3.3a, §3.6, §3.7). A browser's marked EventSource request is owned by one
// stream task: the handler goroutine that runs serveHeld. It is the only
// writer of the browser's connection. Admission, the leg's proxy run and the
// leg's reader each run in their own goroutine and feed the task over
// channels, so nothing they wait on can stall a heartbeat, a cancellation
// or the maximum hold. A leg is admitted by the activator (AdmitHeldLeg), so
// it never counts as activity and never starts a wake.

// HeldConfig holds the held-stream bounds and timings. It is exported so
// tests in other packages can shorten it (SetHeldConfig).
type HeldConfig struct {
	// PerHost and PerBox cap the streams held at once (§3.6). PerChannel
	// caps, within PerBox, the streams held for requests a tunnel or link
	// channel delivered, all channels together.
	PerHost, PerBox, PerChannel int
	// MaxHold recycles a browser connection; Commit is how long the browser
	// may wait for a first response; LegHeader bounds a leg's response
	// headers; WriteDeadline bounds one downstream write; Tick is the
	// heartbeat interval and the admissibility backstop (§3.7).
	MaxHold, Commit, LegHeader, WriteDeadline, Tick time.Duration
	// ReopenSpacing is the least time between two leg opens and the first
	// backoff step; a leg shorter than ShortLeg is a short leg; backoff
	// doubles up to BackoffCap.
	ReopenSpacing, ShortLeg, BackoffCap time.Duration
	// ShortLegsToClose short legs in a row close the browser's stream.
	ShortLegsToClose int
}

// DefaultHeldConfig is the spec's values. PerBox is this box's own, from its
// memory and open-file limit (heldbudget.go).
var DefaultHeldConfig = HeldConfig{
	PerHost: heldPerHost, PerBox: heldPerBox(heldBoxLimits()), PerChannel: heldPerChannel,
	MaxHold: time.Hour, Commit: 2 * time.Second, LegHeader: 10 * time.Second, WriteDeadline: 10 * time.Second, Tick: 25 * time.Second,
	ReopenSpacing: time.Second, ShortLeg: 30 * time.Second, BackoffCap: 30 * time.Second,
	ShortLegsToClose: 5,
}

// SetHeldConfig replaces the held set with an empty one using c. Call it
// before serving: streams held by the old set are not moved.
func (e *Edge) SetHeldConfig(c HeldConfig) { e.held = newHeldSet(c) }

// heldCloseReason is why a held stream ended. finish is the one place every
// stream's end passes through.
type heldCloseReason int

const (
	heldCloseClientGone    heldCloseReason = iota // the browser left
	heldCloseWriteFailed                          // a downstream write or flush failed (deadline included)
	heldCloseMaxHold                              // MaxHold reached
	heldCloseShortLegs                            // ShortLegsToClose short legs in a row
	heldCloseUnmanaged                            // the host left this edge (closeHost)
	heldCloseRefused                              // a reopen was not answered with an event stream
	heldCloseRedirect                             // the first leg answered 3xx; the browser got 204
	heldClosePassThrough                          // the first leg's non-200 answer went to the browser
	heldCloseBadGateway                           // the first leg's 200 was not an identity event stream
	heldCloseEventTooLarge                        // an event exceeded sseMaxEvent
)

var heldCloseNames = [...]string{"client_gone", "write_deadline", "max_hold", "short_legs", "unmanaged", "refused", "redirect", "pass_through", "bad_gateway", "event_too_large"}

func (r heldCloseReason) String() string {
	if int(r) < len(heldCloseNames) {
		return heldCloseNames[r]
	}
	return "unknown"
}

// heldSet is this edge's held streams, by host.
type heldSet struct {
	cfg    HeldConfig
	mu     sync.Mutex
	byHost map[string]map[*heldStream]struct{}
	total  int
	// channel is how many of total a tunnel or link channel delivered.
	channel int
	// Counters (spec §3.9), under mu.
	everHeld bool
	resumes  int64
	overCap  int64
	closes   map[string]int64
	// onFinish is a test seam, nil in production: called after a stream
	// has left the set.
	onFinish func(host string, r heldCloseReason)
	// beforeRegister is a test seam, nil in production: called by
	// serveHeld just before it registers a stream.
	beforeRegister func()
	// afterMapCheck is a test seam, nil in production: called by serveHeld
	// once the published map says this edge holds the host, before the
	// stream's task starts.
	afterMapCheck func()
}

// heldStream is one held stream's entry in the set: the signals other
// goroutines send its task.
type heldStream struct {
	host      string
	channel   bool          // a tunnel or link channel delivered it (PerChannel)
	wakeC     chan struct{} // buffered 1; a full buffer drops the signal
	closeC    chan struct{} // closed once by closeHost
	closeOnce sync.Once
}

func newHeldSet(cfg HeldConfig) *heldSet {
	return &heldSet{cfg: cfg, byHost: make(map[string]map[*heldStream]struct{})}
}

// register adds a stream for host, or returns nil over a cap. channel says
// a tunnel or link channel delivered the request: such a stream keeps one of
// its channel's HTTP/2 streams open for its life, so they have their own cap
// (§3.6).
func (s *heldSet) register(host string, channel bool) *heldStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.everHeld = true
	if s.total >= s.cfg.PerBox || len(s.byHost[host]) >= s.cfg.PerHost || channel && s.channel >= s.cfg.PerChannel {
		s.overCap++
		return nil
	}
	st := &heldStream{host: host, channel: channel, wakeC: make(chan struct{}, 1), closeC: make(chan struct{})}
	m := s.byHost[host]
	if m == nil {
		m = make(map[*heldStream]struct{})
		s.byHost[host] = m
	}
	m[st] = struct{}{}
	s.total++
	if channel {
		s.channel++
	}
	return st
}

// statCloseName maps an internal close reason to a published counter name
// (spec §3.9). Reasons that are not on the list (the browser leaving, a
// first answer passed through or turned into a 502, an oversized event) are
// ordinary ends, not counted. write_deadline also takes any other failed
// downstream write: the task cannot tell a deadline from a reset.
func statCloseName(r heldCloseReason) (string, bool) {
	switch r {
	case heldCloseRefused, heldCloseRedirect, heldCloseMaxHold, heldCloseShortLegs, heldCloseUnmanaged:
		return r.String(), true
	case heldCloseWriteFailed:
		return "write_deadline", true
	}
	return "", false
}

// noteResume counts a leg reopened after its stream was held.
func (s *heldSet) noteResume() {
	s.mu.Lock()
	s.resumes++
	s.mu.Unlock()
}

// stats copies the counters. ok is false when the edge has never held (or
// refused) a stream.
func (s *heldSet) stats() (hs status.HeldStreams, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.everHeld {
		return status.HeldStreams{}, false
	}
	hs = status.HeldStreams{Held: s.total, Resumes: s.resumes, OverCap: s.overCap}
	if len(s.byHost) > 0 {
		hs.Hosts = make(map[string]int, len(s.byHost))
		for h, m := range s.byHost {
			hs.Hosts[h] = len(m)
		}
	}
	if len(s.closes) > 0 {
		hs.Closes = make(map[string]int64, len(s.closes))
		for k, v := range s.closes {
			hs.Closes[k] = v
		}
	}
	return hs, true
}

// HeldStreamStats is a copy of the held-stream counters (spec §3.9).
func (e *Edge) HeldStreamStats() status.HeldStreams {
	if e.held == nil {
		return status.HeldStreams{}
	}
	hs, _ := e.held.stats()
	return hs
}

// HeldStreamsForStatus is HeldStreamStats for the box snapshot: nil when the
// edge has never held a stream, so the key is absent.
func (e *Edge) HeldStreamsForStatus() *status.HeldStreams {
	if e.held == nil {
		return nil
	}
	if hs, ok := e.held.stats(); ok {
		return &hs
	}
	return nil
}

// finish removes st from the set and counts its close. Every held stream
// ends here, with its reason.
func (s *heldSet) finish(st *heldStream, r heldCloseReason) {
	s.mu.Lock()
	if name, ok := statCloseName(r); ok {
		if s.closes == nil {
			s.closes = make(map[string]int64)
		}
		s.closes[name]++
	}
	if m := s.byHost[st.host]; m != nil {
		if _, ok := m[st]; ok {
			delete(m, st)
			s.total--
			if st.channel {
				s.channel--
			}
		}
		if len(m) == 0 {
			delete(s.byHost, st.host)
		}
	}
	s.mu.Unlock()
	if s.onFinish != nil {
		s.onFinish(st.host, r)
	}
}

// wake signals every stream held for host that the host may have become
// admissible. It never blocks; a signal a stream has not taken yet absorbs
// this one.
func (s *heldSet) wake(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for st := range s.byHost[host] {
		select {
		case st.wakeC <- struct{}{}:
		default:
		}
	}
}

// closeHost closes every stream held for host: this edge no longer manages
// it (reload). It returns how many it closed that were not closing yet.
func (s *heldSet) closeHost(host string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for st := range s.byHost[host] {
		st.closeOnce.Do(func() {
			close(st.closeC)
			n++
		})
	}
	return n
}

// hosts lists the hosts with at least one held stream.
func (s *heldSet) hosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.byHost))
	for h := range s.byHost {
		out = append(out, h)
	}
	return out
}

// holdMarker is the opt-in query parameter and its one accepted value
// (spec §3.1).
const holdMarkerName, holdMarkerValue = "carlos_hold", "1"

// stripHoldMarker removes every carlos_hold=1 pair from rawQuery, leaving
// the other pairs byte for byte in their order. marked reports whether one
// was there.
func stripHoldMarker(rawQuery string) (stripped string, marked bool) {
	if !strings.Contains(rawQuery, "hold") && !strings.Contains(rawQuery, "%") {
		return rawQuery, false
	}
	pairs := strings.Split(rawQuery, "&")
	kept := pairs[:0:0]
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if ok {
			dk, err1 := url.QueryUnescape(k)
			dv, err2 := url.QueryUnescape(v)
			if err1 == nil && err2 == nil && dk == holdMarkerName && dv == holdMarkerValue {
				marked = true
				continue
			}
		}
		kept = append(kept, p)
	}
	if !marked {
		return rawQuery, false
	}
	return strings.Join(kept, "&"), true
}

// writeHeldRetry is the over-cap answer (§3.6): one retry event, then close.
func writeHeldRetry(w http.ResponseWriter, deadline time.Duration) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(deadline))
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "retry: 30000\n\n")
	_ = rc.Flush()
	_ = rc.SetWriteDeadline(time.Time{})
}

// serveHeld runs one held stream to completion. proxy is the route's own
// handler chain (up.proxy) and rt its route. It never hands the request to
// the activator's ServeHTTP and never falls back to proxying it as an
// ordinary request.
func (e *Edge) serveHeld(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) {
	s := e.held
	var st *heldStream
	if s != nil && e.act != nil {
		if s.beforeRegister != nil {
			s.beforeRegister()
		}
		st = s.register(rt.Host, fromTunnel(r.Context()) || linkedRequest(r.Context()))
	}
	if st == nil {
		d := DefaultHeldConfig.WriteDeadline
		if s != nil {
			d = s.cfg.WriteDeadline
		}
		writeHeldRetry(w, d)
		return
	}
	// Registered first, then judged against the map published now (T6
	// review finding 3). Reload publishes its map before it sweeps the
	// held set, so a stream registered after the sweep sees the new map
	// here and one registered before it is swept. One this edge no longer
	// holds is closed before any leg is admitted.
	if !e.holdsHost(rt.Host) {
		s.finish(st, heldCloseUnmanaged)
		writeHeldClosed(w, s.cfg.WriteDeadline)
		return
	}
	if s.afterMapCheck != nil {
		s.afterMapCheck()
	}
	// The edge-rules invariant (#1689 R3 I1) once registered: an app that
	// gained rules since its request's admission is never held, asleep or
	// not. Closed like an unheld host, before any leg or held answer.
	if !e.deferredDeliveryAllowed(rt, false) {
		s.finish(st, heldCloseUnmanaged)
		writeHeldClosed(w, s.cfg.WriteDeadline)
		return
	}
	t := &heldTask{
		e: e, cfg: s.cfg, st: st, host: rt.Host, rt: rt, proxy: proxy,
		w: w, rc: http.NewResponseController(w), r: r,
		cursor: r.Header.Get("Last-Event-ID"),
		admitC: make(chan heldAdmit, 1), legC: make(chan heldLegMsg),
	}
	s.finish(st, t.run())
}

// heldTask is one held stream's state, owned by the handler goroutine.
type heldTask struct {
	e     *Edge
	cfg   HeldConfig
	st    *heldStream
	host  string
	rt    registry.Route
	proxy http.Handler
	w     http.ResponseWriter
	rc    *http.ResponseController
	r     *http.Request
	ctx   context.Context

	committed bool      // the browser has a response
	cursor    string    // the last event ID relayed (or the browser's own)
	lastWrite time.Time // last successful downstream write

	admitC      chan heldAdmit
	admitting   bool
	admitExempt bool

	legC         chan heldLegMsg
	leg          *heldLegRun
	headerT      *time.Timer
	passThrough  bool // the first leg's non-SSE answer is being copied
	lastLegStart time.Time
	shortLegs    int

	reopenT      *time.Timer
	reopenExempt bool
}

type heldAdmit struct {
	leg HeldLeg
	err error
}

// heldLegRun is one open leg.
type heldLegRun struct {
	leg    HeldLeg
	cancel context.CancelFunc // ends the leg's request
	quit   chan struct{}      // closed when the task retires the leg
	start  time.Time
	// exempt: opened after a hold, so it is not a short leg (§3.6).
	exempt bool
}

type heldLegMsgKind int

const (
	heldLegHead heldLegMsgKind = iota
	heldLegBlock
	heldLegChunk
	heldLegEnd
)

// heldLegMsg is what a leg's reader hands the task. attr and mark are set
// on the head.
type heldLegMsg struct {
	run    *heldLegRun
	kind   heldLegMsgKind
	status int
	header http.Header
	sse    bool
	attr   heldLegAttr
	mark   pageMark // what the leg's own holder said of its head
	block  sseBlock
	chunk  []byte
	err    error
}

// heldLegAttr is what a leg's own outcome said when its head was written:
// whether the activator answered it and why the edge could not get an
// answer. The task copies it onto the browser's request when that head
// becomes the browser's answer, so the observer files it as it would an
// ordinary request's.
type heldLegAttr struct {
	answered bool
	cause    string
}

var (
	errHeldLegClosed        = errors.New("edge: held leg closed")
	errHeldLegNoResponse    = errors.New("edge: held leg ended without a response")
	errHeldLegHeaderTimeout = errors.New("edge: held leg response headers timed out")
)

func timerC(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

func (t *heldTask) run() heldCloseReason {
	ctx, cancel := context.WithCancel(t.r.Context())
	t.ctx = ctx
	defer t.cleanup(cancel)
	t.lastWrite = time.Now()
	commitT := time.NewTimer(t.cfg.Commit)
	defer commitT.Stop()
	maxT := time.NewTimer(t.cfg.MaxHold)
	defer maxT.Stop()
	tickT := time.NewTimer(t.cfg.Tick)
	defer tickT.Stop()

	t.startAdmit(false)
	for {
		var admitC <-chan heldAdmit
		if t.admitting {
			admitC = t.admitC
		}
		var legC <-chan heldLegMsg
		if t.leg != nil {
			legC = t.legC
		}
		var commitC <-chan time.Time
		if !t.committed {
			commitC = commitT.C
		}
		select {
		case <-ctx.Done():
			return heldCloseClientGone
		case <-t.st.closeC:
			// A reload closed the stream. A browser with no response yet
			// gets the empty event stream, as before registration
			// (writeHeldClosed): EventSource reconnects from that, where an
			// empty plain 200 would stop it for good (§3.4).
			if !t.committed {
				_ = t.commit()
			}
			return heldCloseUnmanaged
		case <-maxT.C:
			// The task only ever writes whole blocks, so this is a block
			// boundary.
			return heldCloseMaxHold
		case <-commitC:
			if err := t.commit(); err != nil {
				return heldCloseWriteFailed
			}
		case res := <-admitC:
			t.admitting = false
			if res.err != nil {
				// Every refusal is the same: hold.
				if err := t.hold(); err != nil {
					return heldCloseWriteFailed
				}
				continue
			}
			// The edge-rules invariant (#1689 R3 I1), at every leg's open,
			// the first included: the leg goes to the stream's own route
			// only while that route and app are still published for the
			// host with confirmed, empty rules. Otherwise the stream ends
			// as a reload's close ends it, and the client reconnects
			// through admission, whatever the reload's sweep has yet to do.
			if !t.e.deferredDeliveryAllowed(t.rt, false) {
				res.leg.Done()
				if !t.committed {
					_ = t.commit()
				}
				return heldCloseUnmanaged
			}
			t.openLeg(res.leg, t.admitExempt)
		case m := <-legC:
			if r, done := t.onLeg(m); done {
				return r
			}
		case <-timerC(t.headerT):
			t.headerT = nil
			if r, done := t.legEnded(); done {
				return r
			}
		case <-timerC(t.reopenT):
			t.reopenT = nil
			t.startAdmit(t.reopenExempt)
		case <-t.st.wakeC:
			if t.holding() {
				t.scheduleReopen(true, 0)
			}
		case <-tickT.C:
			// Due-ness is judged against the clock now, not the timer's
			// fire time: a write that landed just after the timer started
			// (the commit) must not hide a heartbeat that is due.
			//
			// No heartbeat inside a passed-through answer: its body goes to
			// the browser byte for byte.
			next := time.Until(t.lastWrite.Add(t.cfg.Tick))
			if next <= 0 && t.committed && !t.passThrough {
				if err := t.write([]byte(": ping\n")); err != nil {
					return heldCloseWriteFailed
				}
				next = time.Until(t.lastWrite.Add(t.cfg.Tick))
			}
			// The backstop for a lost wake signal (§3.7).
			if t.holding() && t.e.act.HeldAdmissible(t.host) {
				t.scheduleReopen(true, 0)
			}
			if next <= 0 {
				next = t.cfg.Tick
			}
			tickT.Reset(next)
		}
	}
}

// holding: no leg, no admission, no reopen pending. Only a wake signal or a
// tick moves a holding stream.
func (t *heldTask) holding() bool {
	return t.leg == nil && !t.admitting && t.reopenT == nil
}

// cleanup ends whatever the task still has open. An admission in flight is
// waited for (its context is cancelled first), so an admitted leg is always
// Done.
func (t *heldTask) cleanup(cancel context.CancelFunc) {
	cancel()
	if t.leg != nil {
		t.retireLeg()
	}
	if t.admitting {
		if res := <-t.admitC; res.leg != nil {
			res.leg.Done()
		}
		t.admitting = false
	}
	if t.reopenT != nil {
		t.reopenT.Stop()
	}
	if t.headerT != nil {
		t.headerT.Stop()
	}
}

func (t *heldTask) startAdmit(exempt bool) {
	t.admitting, t.admitExempt = true, exempt
	ctx, act, rt, out := t.ctx, t.e.act, t.rt, t.admitC
	go func() {
		leg, err := act.AdmitHeldLeg(ctx, rt)
		if err == nil && leg == nil {
			err = errHeldLegNoResponse
		}
		out <- heldAdmit{leg: leg, err: err}
	}()
}

// scheduleReopen starts a reopen after backoff, never sooner than
// ReopenSpacing after the last leg opened.
func (t *heldTask) scheduleReopen(exempt bool, backoff time.Duration) {
	at := time.Now().Add(backoff)
	if s := t.lastLegStart.Add(t.cfg.ReopenSpacing); s.After(at) {
		at = s
	}
	t.reopenExempt = exempt
	t.reopenT = time.NewTimer(time.Until(at))
}

// hold commits the edge's own response if the browser has none yet; the
// stream then waits for a wake signal or a tick.
func (t *heldTask) hold() error {
	if !t.committed {
		return t.commit()
	}
	return nil
}

// openLeg runs the route's proxy for an admitted leg (§3.3a).
func (t *heldTask) openLeg(leg HeldLeg, exempt bool) {
	ctx, cancel := context.WithCancel(leg.Context())
	if exempt {
		t.e.held.noteResume() // opened after a hold (§3.9)
	}
	run := &heldLegRun{leg: leg, cancel: cancel, quit: make(chan struct{}), start: time.Now(), exempt: exempt}
	t.leg, t.lastLegStart = run, run.start
	req, out := t.legRequest(ctx)
	pr, pw := io.Pipe()
	lw := &heldLegWriter{hdr: make(http.Header), headC: make(chan heldLegHeadMsg, 1), pw: pw, out: out, mark: pageMarkOf(req)}
	proxy := t.proxy
	go func() {
		defer lw.finish()
		defer func() {
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				log.Printf("edge: held leg for %s: proxy panic: %v", req.Host, p)
			}
		}()
		proxy.ServeHTTP(lw, req)
	}()
	go readHeldLeg(run, pr, lw.headC, t.legC)
	t.headerT = time.NewTimer(t.cfg.LegHeader)
}

// legRequest builds a leg's GET from the browser's request (§3.3). The leg
// gets its own outcome: its proxy run is the only writer of it, so a retired
// leg's proxy, still finishing after a replacement starts, shares no state
// with the replacement or the browser's request. What the task needs of it
// comes back with the leg's head (heldLegAttr).
func (t *heldTask) legRequest(ctx context.Context) (*http.Request, *outcome) {
	out := &outcome{start: time.Now()}
	req := t.r.Clone(context.WithValue(ctx, answeredKey{}, out))
	req.Method = http.MethodGet
	req.Body, req.GetBody, req.ContentLength = http.NoBody, nil, 0
	req.URL.RawQuery, _ = stripHoldMarker(t.r.URL.RawQuery)
	req.RequestURI = req.URL.RequestURI()
	// Each leg gets its own page mark holder (pagemark.go). Its context
	// derives from the browser request's, which carries one from ServeHTTP;
	// sharing that one would let a retired leg, still finishing, write the
	// holder its replacement is writing.
	if t.rt.Kind == "instance" {
		req = withPageMarkHolder(req)
	}
	removeHeldHopHeaders(req.Header)
	req.Header.Del("X-Carlos-Sidecar")
	req.Header.Set("Accept-Encoding", "identity")
	if t.cursor != "" {
		req.Header.Set("Last-Event-ID", t.cursor)
	} else {
		req.Header.Del("Last-Event-ID")
	}
	return req, out
}

// retireLeg ends the open leg and deregisters it with the activator.
func (t *heldTask) retireLeg() {
	run := t.leg
	t.leg = nil
	t.passThrough = false
	if t.headerT != nil {
		t.headerT.Stop()
		t.headerT = nil
	}
	close(run.quit)
	run.cancel()
	run.leg.Done()
}

func (t *heldTask) onLeg(m heldLegMsg) (heldCloseReason, bool) {
	if m.run != t.leg {
		return 0, false // a retired leg's late message
	}
	switch m.kind {
	case heldLegHead:
		if t.headerT != nil {
			t.headerT.Stop()
			t.headerT = nil
		}
		if m.run.leg.Context().Err() != nil {
			// Cancelled before it answered: whatever the proxy wrote (its
			// error handler's 502) is not the app's answer.
			return t.legEnded()
		}
		if t.committed {
			// A reopen must answer an identity event stream (§3.3 step 5).
			if !m.sse {
				return heldCloseRefused, true
			}
			return 0, false
		}
		if !m.sse {
			// This head, or the edge's 204 or 502 for it, is the browser's
			// answer: the observer files it with what the leg noted.
			t.attribute(m.attr)
		}
		switch {
		case m.sse:
			if err := t.writeFirstHead(http.StatusOK, m.header, true, m.mark); err != nil {
				return heldCloseWriteFailed, true
			}
		case m.status >= 300 && m.status < 400:
			t.w.Header().Set("Cache-Control", "no-store")
			if err := t.writeHead(http.StatusNoContent); err != nil {
				return heldCloseWriteFailed, true
			}
			return heldCloseRedirect, true
		case m.status == http.StatusOK:
			t.e.logThrottled("held-not-sse|"+t.host, "held stream for "+t.host+": upstream answered 200 without an identity text/event-stream; answered 502")
			if err := t.writeHead(http.StatusBadGateway); err != nil {
				return heldCloseWriteFailed, true
			}
			return heldCloseBadGateway, true
		default:
			if err := t.writeFirstHead(m.status, m.header, false, m.mark); err != nil {
				return heldCloseWriteFailed, true
			}
			t.passThrough = true
		}
	case heldLegBlock:
		if m.block.CommentOnly {
			return 0, false // the edge does its own heartbeats (§3.7)
		}
		if err := t.write(m.block.Raw); err != nil {
			return heldCloseWriteFailed, true
		}
		if m.block.HasID {
			t.cursor = m.block.ID
		}
	case heldLegChunk:
		if err := t.write(m.chunk); err != nil {
			return heldCloseWriteFailed, true
		}
	case heldLegEnd:
		if t.passThrough {
			return heldClosePassThrough, true
		}
		if errors.Is(m.err, errSSEEventTooLarge) {
			return heldCloseEventTooLarge, true
		}
		return t.legEnded()
	}
	return 0, false
}

// attribute copies a first leg's attribution onto the browser's request's
// outcome. Only the task goroutine writes that outcome.
func (t *heldTask) attribute(a heldLegAttr) {
	if o := outcomeFrom(t.r); o != nil {
		o.answered, o.cause = a.answered, a.cause
	}
}

// legEnded handles the open leg ending without a terminal answer (§3.3 step
// 6, §3.6): reopen if the host is admissible, otherwise hold.
func (t *heldTask) legEnded() (heldCloseReason, bool) {
	run := t.leg
	byActivator := run.leg.Context().Err() != nil && t.ctx.Err() == nil
	lasted := time.Since(run.start)
	t.retireLeg()
	// A leg that lasted ShortLeg or more resets the count however it ended
	// (§3.6), before the hold and exemption branches below.
	if lasted >= t.cfg.ShortLeg {
		t.shortLegs = 0
	}
	if !t.e.act.HeldAdmissible(t.host) {
		if err := t.hold(); err != nil {
			return heldCloseWriteFailed, true
		}
		return 0, false
	}
	switch {
	case byActivator, run.exempt:
		// A swap, or the first leg after a hold: not a short leg.
		t.scheduleReopen(false, 0)
	case lasted < t.cfg.ShortLeg:
		t.shortLegs++
		if t.shortLegs >= t.cfg.ShortLegsToClose {
			return heldCloseShortLegs, true
		}
		t.scheduleReopen(false, t.backoff())
	default:
		t.scheduleReopen(false, 0)
	}
	return 0, false
}

// backoff is ReopenSpacing doubled per short leg after the first, capped.
func (t *heldTask) backoff() time.Duration {
	d := t.cfg.ReopenSpacing
	for i := 1; i < t.shortLegs && d < t.cfg.BackoffCap; i++ {
		d *= 2
	}
	return min(d, t.cfg.BackoffCap)
}

// commit writes the edge's own held response (§3.3 step 4).
func (t *heldTask) commit() error {
	h := t.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	t.committed = true
	var seed []byte
	if t.cursor != "" && !strings.ContainsAny(t.cursor, "\r\n\x00") {
		seed = []byte("id: " + t.cursor + "\n\n")
	}
	return t.writeHeadAndBody(http.StatusOK, seed)
}

// writeFirstHead writes the first leg's status and headers as the
// browser's. For an event stream the framing headers go and Cache-Control
// is no-store (§3.3 step 3). The leg's page mark becomes the browser
// request's (pagemark.go): this head is the response the browser gets, so
// the page diagnostics see the app's marker on it.
func (t *heldTask) writeFirstHead(status int, src http.Header, sse bool, mark pageMark) error {
	if m := pageMarkOf(t.r); m != nil {
		*m = mark
	}
	h := src.Clone()
	removeHeldHopHeaders(h)
	// No first-leg answer redirects the browser (§3.3 step 3).
	h.Del("Location")
	if sse {
		h.Del("Content-Length")
		h.Del("Content-Encoding")
		h.Set("Cache-Control", "no-store")
	}
	dst := t.w.Header()
	for k, vs := range h {
		dst[k] = vs
	}
	return t.writeHead(status)
}

func (t *heldTask) writeHead(status int) error {
	t.committed = true
	return t.writeHeadAndBody(status, nil)
}

// writeHeadAndBody and write are the only downstream writes. Each arms the
// write deadline, writes, flushes and disarms it before the task waits
// again: on HTTP/2 an armed deadline resets the stream when it expires even
// with no write pending, so it must bound one write, never the idle time.
func (t *heldTask) writeHeadAndBody(status int, body []byte) error {
	_ = t.rc.SetWriteDeadline(time.Now().Add(t.cfg.WriteDeadline))
	t.w.WriteHeader(status)
	var err error
	if len(body) > 0 {
		_, err = t.w.Write(body)
	}
	if err == nil {
		err = t.rc.Flush()
	}
	_ = t.rc.SetWriteDeadline(time.Time{})
	if err == nil {
		t.lastWrite = time.Now()
	}
	return err
}

func (t *heldTask) write(b []byte) error {
	_ = t.rc.SetWriteDeadline(time.Now().Add(t.cfg.WriteDeadline))
	_, err := t.w.Write(b)
	if err == nil {
		err = t.rc.Flush()
	}
	_ = t.rc.SetWriteDeadline(time.Time{})
	if err == nil {
		t.lastWrite = time.Now()
	}
	return err
}

// removeHeldHopHeaders deletes hop-by-hop headers: Connection and every
// name it lists, Keep-Alive, Proxy-*, TE, Trailer, Transfer-Encoding and
// Upgrade.
func removeHeldHopHeaders(h http.Header) {
	for _, v := range h["Connection"] {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for k := range h {
		lk := strings.ToLower(k)
		switch {
		case strings.HasPrefix(lk, "proxy-"),
			lk == "connection", lk == "keep-alive", lk == "te", lk == "trailer",
			lk == "transfer-encoding", lk == "upgrade":
			delete(h, k)
		}
	}
}

// isHeldSSE reports whether a leg's head is 200 identity text/event-stream.
func isHeldSSE(status int, h http.Header) bool {
	if status != http.StatusOK {
		return false
	}
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mt != "text/event-stream" {
		return false
	}
	for _, v := range h.Values("Content-Encoding") {
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return false
			}
		}
	}
	return true
}

// heldLegHeadMsg is a leg's status and a copy of its headers; status 0 means
// the proxy returned without answering.
type heldLegHeadMsg struct {
	status int
	header http.Header
	attr   heldLegAttr
	mark   pageMark
}

// heldLegWriter is the response writer a leg's proxy run writes into: it
// hands the status and a header copy over once, then pipes body bytes to
// the leg's reader. Only the proxy goroutine uses it, and out, the leg's
// own outcome.
type heldLegWriter struct {
	hdr   http.Header
	sent  bool
	headC chan heldLegHeadMsg
	pw    *io.PipeWriter
	out   *outcome
	mark  *pageMark // the leg request's holder; nil off an instance route
}

// attr reads the leg's outcome, on the proxy goroutine that writes it.
func (lw *heldLegWriter) attr() heldLegAttr {
	if lw.out == nil {
		return heldLegAttr{}
	}
	return heldLegAttr{answered: lw.out.answered, cause: lw.out.cause}
}

func (lw *heldLegWriter) Header() http.Header { return lw.hdr }

func (lw *heldLegWriter) WriteHeader(code int) {
	if lw.sent || (code >= 100 && code < 200 && code != http.StatusSwitchingProtocols) {
		return // informational answers are not the leg's head
	}
	lw.sent = true
	var mark pageMark
	if lw.mark != nil {
		mark = *lw.mark
	}
	lw.headC <- heldLegHeadMsg{status: code, header: lw.hdr.Clone(), attr: lw.attr(), mark: mark}
}

func (lw *heldLegWriter) Write(b []byte) (int, error) {
	if !lw.sent {
		lw.WriteHeader(http.StatusOK)
	}
	return lw.pw.Write(b)
}

func (lw *heldLegWriter) Flush() {
	if !lw.sent {
		lw.WriteHeader(http.StatusOK)
	}
}

func (lw *heldLegWriter) finish() {
	if !lw.sent {
		lw.sent = true
		lw.headC <- heldLegHeadMsg{}
	}
	_ = lw.pw.Close()
}

// readHeldLeg reads one leg for the task: its head, then whole SSE blocks
// (or raw chunks when the head is not an event stream), then its end. It
// stops when the task retires the leg, and closes the pipe so the proxy
// run's writes fail and it returns.
func readHeldLeg(run *heldLegRun, pr *io.PipeReader, headC <-chan heldLegHeadMsg, out chan<- heldLegMsg) {
	defer pr.CloseWithError(errHeldLegClosed)
	send := func(m heldLegMsg) bool {
		m.run = run
		select {
		case out <- m:
			return true
		case <-run.quit:
			return false
		}
	}
	var hd heldLegHeadMsg
	select {
	case hd = <-headC:
	case <-run.quit:
		return
	}
	if hd.status == 0 {
		send(heldLegMsg{kind: heldLegEnd, err: errHeldLegNoResponse})
		return
	}
	sse := isHeldSSE(hd.status, hd.header)
	if !send(heldLegMsg{kind: heldLegHead, status: hd.status, header: hd.header, sse: sse, attr: hd.attr, mark: hd.mark}) {
		return
	}
	if sse {
		rd := newSSEReader(pr)
		for {
			b, err := rd.Next()
			if err != nil {
				send(heldLegMsg{kind: heldLegEnd, err: err})
				return
			}
			if !send(heldLegMsg{kind: heldLegBlock, block: b}) {
				return
			}
		}
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := pr.Read(buf)
		if n > 0 && !send(heldLegMsg{kind: heldLegChunk, chunk: append([]byte(nil), buf[:n]...)}) {
			return
		}
		if err != nil {
			send(heldLegMsg{kind: heldLegEnd, err: err})
			return
		}
	}
}
