package edge

// Region HA forwarding at the front door (region HA P1b-2; spec 2026-10-26
// §6.2, §6.4). A visitor's request for a born-HA host that reaches a box
// which does not hold the host's lease goes to the box that does, over the
// signed backhaul hop, before this box runs any per-request step: the gate,
// the door scope, the import and plan gates, the guards, request records,
// rate limits, assets, compression, the cache, usage and analytics. A
// forwarded request therefore has one box doing every one of them, the
// holder, exactly as a cross-region backhaul does today.
//
// The activator says WHETHER and to WHICH box (HAForwarder, found on the
// edge's own Activator); the edge says whether that box is in its view
// (boxInView) and owns the hop and its failure answers. One hop, ever: a
// verified hop is never forwarded (frontForwardHA's first test, and
// forwardHA's own), and the holder answers what it cannot serve itself.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// HAForwarder is the activator's half of region HA forwarding. The edge finds
// it with a type assertion on its Activator; an activator without it, or no
// activator, forwards nothing.
//
// ForwardTarget says what to do with a request for rt: forward it to a box,
// refuse it at the front door, or serve it here. NoteForward reports how a
// forward went, with the decision's Gen, so the activator's holder cache can
// follow it and ignore an outcome older than what it has learned since. host
// is rt.Host, the route's own host, never an alias the request named.
type HAForwarder interface {
	ForwardTarget(ctx context.Context, rt registry.Route, snapshot func() boxchoice.WakeSnapshot) ForwardDecision
	NoteForward(host string, res ForwardResult)
}

// HAForwarderFromMemory is the in-memory half of HAForwarder, for a request
// on the edge-held streams path (spec 2026-10-28 §2, §4: no bucket read on
// the hold path). ForwardTargetFromMemory answers as ForwardTarget would
// when that answer needs no read of the host's lock; ok is false when it
// would (a holder-cache miss), and nothing is read.
type HAForwarderFromMemory interface {
	ForwardTargetFromMemory(rt registry.Route, snapshot func() boxchoice.WakeSnapshot) (d ForwardDecision, ok bool)
}

// ForwardKind distinguishes lease holders from short-lived routing advice.
type ForwardKind uint8

const (
	Holder ForwardKind = iota
	Recovery
	Placement
)

// ForwardDecision is ForwardTarget's answer. The zero value serves locally.
type ForwardDecision struct {
	Kind        ForwardKind
	PeerGen     uint64
	Unavailable bool
	// Ref is the box to forward the request to.
	Ref string
	// Refuse answers the request at the front door as an unreachable forward
	// is answered (503, Retry-After: 10), without forwarding it or running
	// anything else: the host's holder did not answer a forward moments ago.
	Refuse bool
	// Gen is the activator's token for this forward, handed back in
	// ForwardResult.
	Gen uint64
}

// ForwardOutcome describes a forward's result or an in-flight observation.
type ForwardOutcome int

const (
	// ForwardNotInView: the named box is not in this box's view, or no mesh
	// key is mirrored. Nothing was written; the request is served here.
	ForwardNotInView ForwardOutcome = iota
	// ForwardUnreachable: the named box could not be connected to within
	// forwardDialTimeout. This box answered 503, Retry-After: 10
	// (answerHolderUnreachable).
	ForwardUnreachable
	// ForwardDone: the request went to the named box and its answer, whatever
	// it was, was relayed, or this box refused the hop itself (Status 0).
	ForwardDone
	// ForwardCanceled: the client left before final headers, or the dial
	// timed out in the queue. Neither is evidence of target reachability.
	ForwardCanceled
	// ForwardSilent: a connected holder sent no final headers within
	// holderHeaderSuspectAfter. The original request is still running.
	ForwardSilent
)

// ForwardResult is what NoteForward is told. Ref and Gen are the decision's:
// the box the request was sent to and the activator's token. Status is the upstream's status, 0 when no
// answer came back from it (a hop this box refused, or a failure after
// connecting). Holder is the upstream's X-Carlos-Holder, "" when absent.
type ForwardResult struct {
	Kind    ForwardKind
	PeerGen uint64
	Outcome ForwardOutcome
	Ref     string
	Gen     uint64
	Status  int
	Holder  string
}

// holderHeader is the holder's diagnostic on an answer to a forwarded
// request: the box that holds the lease, or "none". Only the platform sets
// it; an app's is removed at the tenant response boundary (responseModifier).
const holderHeader = "X-Carlos-Holder"

// stripAppHolder removes an app's X-Carlos-Holder from resp at the tenant
// response boundary (responseModifier): the header, the announced trailer
// name now, and the trailer value, announced or not, when the body closes,
// which is when httputil.ReverseProxy has filled resp.Trailer and before it
// copies it out (stripAssetTrailers' arrangement). A 101 keeps its body: it
// is the raw connection, and carries no trailers.
func stripAppHolder(resp *http.Response) {
	resp.Header.Del(holderHeader)
	resp.Trailer.Del(holderHeader)
	if resp.StatusCode == http.StatusSwitchingProtocols || resp.Body == nil {
		return
	}
	resp.Body = &trailerCookieBody{ReadCloser: resp.Body, close: func() {
		resp.Trailer.Del(holderHeader)
	}}
}

// forwardDialTimeout bounds connecting to the holder, TCP and TLS together.
// Shorter than backhaulDialTimeout: the holder is in this box's own region,
// and a holder that does not answer in 2 s is treated as gone (the 503 tells
// the visitor to come back once the activator has looked again).
const forwardDialTimeout = 2 * time.Second

// forwardDial makes the TCP connection to a holder at addr. A var only so a
// test can point it at another listener or make it stall; the deadline is on
// ctx.
var forwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// forwardConnectError marks a failure to connect to the holder, as against a
// failure after connecting, so the error answer can tell them apart.
type forwardConnectError struct{ err error }

func (e *forwardConnectError) Error() string { return "connect: " + e.err.Error() }
func (e *forwardConnectError) Unwrap() error { return e.err }

// errForwardDialQueued is a request whose deadline passed while it waited
// behind another request's dial to the holder. It never dialled, so it says
// nothing about whether the holder is reachable: the visitor gets the
// unreachable answer, but the forward is not reported unreachable (the dial
// it waited on reports its own outcome).
var errForwardDialQueued = errors.New("waited out the deadline behind another dial to the holder")

// frontForwardHA is the front-door decision, called in ServeHTTP right after
// route lookup. It reports whether it answered. False, serve here, unless the
// request has a local route (the caller's ok), is not a verified hop, a door
// call or a tunnel delivery, its route is born HA, activator-managed and not
// reached through a regional name, and the activator names a box or refuses.
// A refusal is answered here as an unreachable forward is, and nothing is
// dialled or noted. Otherwise the request is forwarded, the activator is told
// how it went, and it is answered unless the box was not in view.
func (e *Edge) frontForwardHA(w http.ResponseWriter, r *http.Request, host string, up upstream, hopped, isDoor bool) bool {
	if hopped || isDoor || hopVerified(r.Context()) || fromTunnel(r.Context()) {
		return false
	}
	if !up.route.HA || !up.hibernating || up.regional != regionalNone {
		return false
	}
	fw, ok := e.act.(HAForwarder)
	if !ok {
		return false
	}
	snapshot := func() boxchoice.WakeSnapshot {
		m := e.homes.Load()
		if m == nil {
			return boxchoice.WakeSnapshot{}
		}
		return m.wakeSnapshot(up.route, time.Now())
	}
	var d ForwardDecision
	if markedRequest(r) && up.route.Hibernate {
		// A marked request to a hibernating HA route (edge-held streams
		// T6 review finding 4) is routed from memory only: the hold path
		// reads no bucket. One that is not a held-stream request is left to
		// this box's classification, which answers it 400 as the holder
		// would. A held-stream request whose holder is not known without a
		// lock read gets the over-cap answer, one retry event, and the
		// browser comes back once the cache has learned the holder from
		// other traffic.
		if !isHeldStreamRequest(r) {
			return false
		}
		mem, ok := fw.(HAForwarderFromMemory)
		if ok {
			d, ok = mem.ForwardTargetFromMemory(up.route, snapshot)
		}
		if !ok {
			e.answerHeldRetry(w)
			return true
		}
	} else {
		d = fw.ForwardTarget(r.Context(), up.route, snapshot)
	}
	if d.Unavailable {
		HAUnavailableResponse(w, r)
		return true
	}
	if d.Refuse {
		answerHolderUnreachable(w, r)
		return true
	}
	if d.Ref == "" {
		return false
	}
	res := e.forwardHAAndNote(w, r, host, up.route, fw, d)
	if res.Outcome == ForwardNotInView && !e.localPoolEligible(up.route) {
		HAUnavailableResponse(w, r)
		return true
	}
	if res.Outcome == ForwardNotInView && d.Kind == Placement {
		answerHolderUnreachable(w, r)
		return true
	}
	return res.Outcome != ForwardNotInView
}

func (e *Edge) forwardHAAndNote(w http.ResponseWriter, r *http.Request, host string, rt registry.Route, fw HAForwarder, d ForwardDecision) ForwardResult {
	var observation *forwardDialObservation
	if d.Kind != Holder {
		observation = &forwardDialObservation{report: func() {
			fw.NoteForward(rt.Host, ForwardResult{Outcome: ForwardUnreachable, Ref: d.Ref, Gen: d.Gen, Kind: d.Kind, PeerGen: d.PeerGen})
		}}
		r = r.WithContext(context.WithValue(r.Context(), forwardDialObservationKey{}, observation))
	}
	res := e.forwardHAObserved(w, r, host, d, func(res ForwardResult) {
		fw.NoteForward(rt.Host, res)
	})
	if d.Kind != Holder || res.Status == 0 {
		fw.NoteForward(rt.Host, res)
	}
	if observation != nil {
		observation.update(false, res.Outcome == ForwardCanceled)
	}
	return res
}

// forwardHA sends r to the box labelled d.Ref over a signed hop for host. A
// box out of view, or no mesh key, writes nothing and answers
// ForwardNotInView. Otherwise the hop is admitted and signed as backhaulTo's
// is, over this edge's forward transport to the box. A failure to connect is
// answered 503, Retry-After: 10; every other answer is the holder's, relayed
// as is.
//
// It repeats the arrived-hop guard: a verified hop is never forwarded, so a
// forwarding loop needs this line and frontForwardHA's to be wrong at once.
func (e *Edge) forwardHA(w http.ResponseWriter, r *http.Request, host string, d ForwardDecision) ForwardResult {
	return e.forwardHAObserved(w, r, host, d, nil)
}

func (e *Edge) forwardHAObserved(w http.ResponseWriter, r *http.Request, host string, d ForwardDecision, note func(ForwardResult)) ForwardResult {
	ref := d.Ref
	res := ForwardResult{Outcome: ForwardNotInView, Ref: ref, Gen: d.Gen, Kind: d.Kind, PeerGen: d.PeerGen}
	m := e.homes.Load()
	if m == nil || hopVerified(r.Context()) {
		return res
	}
	dial, ok := m.boxInView(ref, time.Now())
	if !ok {
		return res
	}
	key := signingKey(m.meshKeys())
	if len(key) == 0 {
		e.logThrottled("forward-no-mesh-key", fmt.Sprintf("%s is held on %s but no mesh key is mirrored; serving here", host, ref))
		return res
	}
	res.Outcome = ForwardDone
	stopObservation := func() {}
	if d.Kind == Holder && note != nil {
		silent := res
		silent.Outcome = ForwardSilent
		var ctx context.Context
		ctx, stopObservation = observeHolderHeaders(r.Context(), func() { note(silent) })
		r = r.WithContext(ctx)
		defer stopObservation()
	}
	onError := func(w http.ResponseWriter, r *http.Request, err error) {
		if res.Status == 0 && (r.Context().Err() != nil || errors.Is(err, errForwardDialQueued)) {
			res.Outcome = ForwardCanceled
		}
		var connect *forwardConnectError
		if errors.Is(err, errForwardDialQueued) && r.Context().Err() == nil {
			e.logThrottled("forward-queued "+ref, fmt.Sprintf("forward %s → %s (%s): %v; answering 503 + Retry-After: 10", host, ref, dial, err))
			answerHolderUnreachable(w, r)
			return
		}
		if errors.As(err, &connect) && r.Context().Err() == nil {
			e.logThrottled("forward-unreachable "+ref, fmt.Sprintf("forward %s → %s (%s): %v; answering 503 + Retry-After: 10", host, ref, dial, err))
			res.Outcome = ForwardUnreachable
			answerHolderUnreachable(w, r)
			return
		}
		// After connecting, or the client left: backhaul's bad gateway.
		e.logThrottled("forward-error "+ref, fmt.Sprintf("forward %s → %s (%s): %v", host, ref, dial, err))
		w.WriteHeader(http.StatusBadGateway)
	}
	onResponse := func(resp *http.Response) {
		// ModifyResponse sees final headers, including 101; 100/103 bypass it.
		stopObservation()
		res.Status = resp.StatusCode
		res.Holder = resp.Header.Get(holderHeader)
		if d.Kind == Holder && note != nil {
			note(res)
		}
	}
	e.hopTo(w, r, host, dial, ref, key, "forward", e.forwardTransport(dial), onError, onResponse)
	return res
}

const holderHeaderSuspectAfter = 3 * time.Second

// Observation never cancels the transport. Joining at final headers orders
// their confirmation after any suspicion already being reported. Joining on
// completion also covers proxy panics when a streaming client disconnects.
func observeHolderHeaders(ctx context.Context, report func()) (context.Context, func()) {
	connected := make(chan struct{})
	var connectedOnce sync.Once
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		connectedOnce.Do(func() { close(connected) })
	}})
	stop, done := make(chan struct{}), make(chan struct{})
	timer := time.NewTimer(holderHeaderSuspectAfter)
	go func() {
		defer close(done)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-timer.C:
		}
		// Time spent waiting for a connection says nothing about the target.
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-connected:
		}
		if ctx.Err() == nil {
			report()
		}
	}()
	var stopOnce sync.Once
	return ctx, func() {
		stopOnce.Do(func() { close(stop) })
		<-done
	}
}

// answerHolderUnreachable is the answer to a request whose holder could not
// be connected to, now or moments ago: 503, Retry-After: 10.
func answerHolderUnreachable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "10")
	MarkAnswered(r)
	http.Error(w, "instance is waking elsewhere; retry shortly", http.StatusServiceUnavailable)
}

// forwardTransport is the cached transport to the holder at dial, as
// backhaulTransport is per EIP and for the same reasons, with one difference:
// connecting (TCP and TLS) has forwardDialTimeout in all, and a failure there
// is a forwardConnectError. A separate cache, so backhaulTo's 5 s transports
// to the same address are never this one.
//
// Its TCP dials go through one forwardDialGate, the transport being one per
// holder address: at most one TCP dial to a holder is in flight, however many
// requests need a connection and whatever the holder cache believes.
//
// It does the TLS itself (DialTLSContext) so that the deadline and the error
// mark cover the handshake too. Verification is backhaulTransport's: the
// system roots (backhaulRootCAs) and the host from the outbound URL's
// authority. No ALPN is offered, so the hop speaks HTTP/1.1 and an upgrade
// passes through.
func (e *Edge) forwardTransport(dial string) *http.Transport {
	if tr, ok := e.forwardTransports.Load(dial); ok {
		return tr.(*http.Transport)
	}
	gate := &forwardDialGate{}
	tr := &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			name, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, &forwardConnectError{err}
			}
			ctx, cancel := context.WithTimeout(ctx, forwardDialTimeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			raw, err := gate.dial(ctx, func(ctx context.Context) (net.Conn, error) {
				return forwardDial(ctx, network, net.JoinHostPort(dial, backhaulPort))
			})
			if err != nil {
				if observation, ok := ctx.Value(forwardDialObservationKey{}).(*forwardDialObservation); ok && !errors.Is(err, errForwardDialQueued) {
					observation.update(true, false)
				}
				return nil, &forwardConnectError{err}
			}
			// A certificate result belongs to this host and request, never to
			// the address's TCP waiters or standing failure. Let the handshake
			// finish after cancellation, within the original dial deadline.
			hctx, hcancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
			defer hcancel()
			conn := tls.Client(raw, &tls.Config{ServerName: name, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12})
			if err := conn.HandshakeContext(hctx); err != nil {
				raw.Close()
				if observation, ok := ctx.Value(forwardDialObservationKey{}).(*forwardDialObservation); ok {
					observation.update(true, false)
				}
				return nil, &forwardConnectError{err}
			}
			return conn, nil
		},
		ResponseHeaderTimeout: backhaulHeaderTimeout,
		// The client's Accept-Encoding goes to the holder as sent. Without
		// this the transport would ask for gzip on the client's behalf and
		// undo it here, and the holder would meter the compressed bytes
		// while this box delivered more.
		DisableCompression:  true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
	if existing, loaded := e.forwardTransports.LoadOrStore(dial, tr); loaded {
		return existing.(*http.Transport)
	}
	return tr
}

// forwardDialGate serializes one holder address's TCP dials: at most one is
// in flight, always. A dial that arrives while one is in flight waits for
// its outcome. A failure answers every waiter at once with its error, and
// every dial that arrives until the failed one's forwardDialTimeout has run
// out: a box that refuses at once costs no more dials than one that does
// not answer. A success lets the next waiter take the gate and dial, while
// the rest wait on that one; a burst toward a healthy holder dials one at a
// time, which a same-region, millisecond dial affords. Each caller's own
// deadline (forwardTransport's forwardDialTimeout) bounds its whole wait,
// queueing and dial together. The dial in flight is detached from its
// caller's cancellation, not from its deadline, so a visitor hanging up
// does not fail the others.
type forwardDialGate struct {
	mu   sync.Mutex
	last *forwardDialCall
}

type forwardDialCall struct {
	done  chan struct{}
	err   error
	until time.Time // a failure answers later dials until then
}

func (g *forwardDialGate) dial(ctx context.Context, connect func(context.Context) (net.Conn, error)) (net.Conn, error) {
	for {
		g.mu.Lock()
		c := g.last
		if c == nil {
			break // g.mu held: take the gate
		}
		select {
		case <-c.done:
			if c.err != nil && time.Now().Before(c.until) {
				g.mu.Unlock()
				return nil, c.err
			}
		default:
			g.mu.Unlock()
			select {
			case <-c.done:
			case <-ctx.Done():
				return nil, fmt.Errorf("%w: %w", errForwardDialQueued, ctx.Err())
			}
			if c.err != nil {
				return nil, c.err // the dial waited on failed: so do its waiters
			}
			continue // it connected: take the gate, or wait on whoever did
		}
		break // settled and not a standing failure: take the gate
	}
	c := &forwardDialCall{done: make(chan struct{})}
	g.last = c
	g.mu.Unlock()
	start := time.Now()
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forwardDialTimeout)
	if d, ok := ctx.Deadline(); ok {
		cancel()
		dctx, cancel = context.WithDeadline(context.WithoutCancel(ctx), d)
	}
	defer cancel()
	conn, err := connect(dctx)
	g.mu.Lock()
	c.err, c.until = err, start.Add(forwardDialTimeout)
	close(c.done)
	g.mu.Unlock()
	return conn, err
}

// A cancelled forward and its detached dial can finish in either order.
// Report a real dial failure once both are known; NoteForward still owns all
// suspicion and generation checks. A healthy dial or queue timeout adds no note.
type forwardDialObservationKey struct{}
type forwardDialObservation struct {
	mu                         sync.Mutex
	failed, canceled, reported bool
	report                     func()
}

func (o *forwardDialObservation) update(failed, canceled bool) {
	o.mu.Lock()
	o.failed = o.failed || failed
	o.canceled = o.canceled || canceled
	report := o.failed && o.canceled && !o.reported
	if report {
		o.reported = true
	}
	o.mu.Unlock()
	if report {
		o.report()
	}
}
