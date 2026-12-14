package edge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/textproto"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

const (
	// After this long with no response headers the edge asks whether the
	// copy is still there, and re-sends only when the copy's tunnel fails a
	// ping. A copy that is merely slow keeps the request (#1777): the app
	// finishes an abandoned request anyway, so a re-send doubles its work.
	replicaAttemptTimeout  = 3 * time.Second
	replicaLivenessTimeout = 2 * time.Second
	// copy SR-3-C01
	replicaUnavailable = "no healthy copy is available. try again shortly"
	// copy SR-3-C02
	replicaNotRepeated = "the connection to this copy ended before it answered. this request was not repeated"
)

var errReplicaUnavailable = errors.New(replicaUnavailable)

type replicaUnrepeatedError struct{ error }

func (e *replicaUnrepeatedError) Unwrap() error { return e.error }

type replicaTransport struct {
	host, fleet string
	p           *replicaProber
	hub         *TunnelHub
	cursor      atomic.Uint64
	// handoff, when set, is the forward row this set replaced on this hub
	// (R23, replicaHandoff). Reload sets it once, before the proxy serves.
	handoff *replicaHandoff
	// warm, when set, is the edge's warm-up (fleetwarm.go): the set's body
	// admission (replicaBodyProxy, awaitCopy) holds a request that finds no
	// live copy in it. RoundTrip never holds. Reload sets it once, before
	// serving.
	warm *fleetWarm
	// Test seam for the interval between transport completion and timer stop.
	afterRoundTrip func(context.Context)
	// Test seam for the liveness check; nil pings the copy's tunnel.
	alive func(ctx context.Context, channel string) (uint64, error)
	// Test seam for the interval between selecting a copy and dispatching
	// to it: a channel that dies there was chosen while it was live.
	beforeAttempt func(box string)
	// Test seam right after the one prober snapshot RoundTrip decides from
	// (R25): a copy's first rise there must not lose the request.
	afterSelect func()
}

func replicaProxy(host, fleet string, p *replicaProber, hub *TunnelHub) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:   tunnelRewrite,
		Transport: &replicaTransport{host: host, fleet: fleet, p: p, hub: hub},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errReplicaUnavailable) {
				noteCause(r, apperr.CauseFleetDark)
				answerWithoutBody(w, r, func() { Unavailable(w, "replica-unavailable", replicaUnavailable, 2) })
				return
			}
			if tunnelUpgradeError(w, r, err, hub) {
				return
			}
			var unrepeated *replicaUnrepeatedError
			if errors.As(err, &unrepeated) {
				noteCause(r, tunnelCause(r, err))
				http.Error(w, replicaNotRepeated, http.StatusBadGateway)
				return
			}
			defaultProxyError(tunnelCause)(w, r, err)
		},
	}
}

func (t *replicaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Capture once: a request never cycles around or expands its retry budget.
	// R25: the live copies and whether the replaced forward row still
	// serves come from ONE prober snapshot. A copy's first rise flips its
	// health and its risen latch under the prober's lock together, so the
	// snapshot shows either no live copy and not risen (the handoff box
	// serves), or a live copy (the set serves); never an empty set that has
	// risen since, which would answer 503 with a healthy copy up.
	incarnation := ""
	if t.handoff != nil {
		incarnation = t.handoff.incarnation
	}
	live, risen := t.p.Select(t.host, incarnation)
	if t.afterSelect != nil {
		t.afterSelect()
	}
	if len(live) == 0 && t.handoff != nil && !risen {
		return t.handoffRoundTrip(req)
	}
	// No live copy and no handoff target: refused at once, with nothing
	// sent. The warm-up's one hold (hub HA spec §3.4, S2: at most one per
	// request, before its body is prepared) belongs to the set's body
	// admission in front (replicaBodyProxy, awaitCopy). A copy that was
	// there when it let the request through and is gone now, after the
	// body was buffered, does not earn the request a second hold.
	if len(live) == 0 {
		return nil, errReplicaUnavailable
	}
	body, getBody := replicaReplayableBody(req)
	owned := false
	defer func() {
		if !owned && body != nil {
			body.Close()
		}
	}()
	start := (t.cursor.Add(1) - 1) % uint64(len(live))
	last := errReplicaUnavailable
	attempts := 0
	// dispatched: the last attempt may have reached the box. consumed: it
	// may have spent the body, so another attempt needs a fresh copy.
	var dispatched, consumed, anyDispatched bool
	var started atomic.Bool
	for i := 0; i < len(live); i++ {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		candidate := live[(int(start)+i)%len(live)]
		if i > 0 {
			stillLive := false
			for _, c := range t.p.Live(t.host) {
				if c.Box == candidate.Box && c.Incarnation == candidate.Incarnation {
					stillLive = true
					break
				}
			}
			if !stillLive {
				continue
			}
		}
		if i > 0 && consumed && body != nil {
			if getBody == nil {
				return nil, &replicaUnrepeatedError{last}
			}
			next, err := getBody()
			if err != nil {
				return nil, err
			}
			body = replicaBody(next)
			owned = false
		}
		box := candidate.Box
		attempts++
		if o := outcomeFrom(req); o != nil {
			o.replicaBox = box
			o.replicaAttempts = attempts
		}
		// Only a replayable read with another live candidate gets a header
		// timer. Slow writes and the last attempt retain legacy behavior.
		canTimeOut := false
		if replicas.RetryAllowed(req.Method, true, started.Load()) && (body == nil || getBody != nil) {
			current := t.p.Live(t.host)
			for j := i + 1; j < len(live) && !canTimeOut; j++ {
				next := live[(int(start)+j)%len(live)]
				for _, c := range current {
					if c.Box == next.Box && c.Incarnation == next.Incarnation {
						canTimeOut = true
						break
					}
				}
			}
		}
		ctx, cancel := context.WithCancel(req.Context())
		attemptCtx, channel := ctx, t.fleet+"/"+box
		// probeFailed: the timer cancelled this attempt because the copy
		// failed its liveness ping (not because the client went away).
		// probedGen is the connection generation the failed ping reached.
		var probeFailed atomic.Bool
		var probedGen atomic.Uint64
		var timerMu sync.Mutex
		var timer *time.Timer
		headersDone := false
		startTimer := func() {
			timerMu.Lock()
			defer timerMu.Unlock()
			if canTimeOut && !headersDone && timer == nil {
				timer = time.AfterFunc(replicaAttemptTimeout, func() {
					timerMu.Lock()
					done := headersDone
					timerMu.Unlock()
					if done {
						return
					}
					// Ping outside the lock: headers may arrive meanwhile and
					// must not wait on it. A copy that answers keeps the request.
					pctx, pcancel := context.WithTimeout(attemptCtx, replicaLivenessTimeout)
					gen, err := t.copyAlive(pctx, channel)
					pcancel()
					if err == nil {
						return
					}
					timerMu.Lock()
					defer timerMu.Unlock()
					if !headersDone {
						if req.Context().Err() == nil {
							probedGen.Store(gen)
							probeFailed.Store(true)
						}
						cancel()
					}
				})
			}
		}
		stopTimer := func() {
			timerMu.Lock()
			defer timerMu.Unlock()
			headersDone = true
			if timer != nil {
				timer.Stop()
			}
		}
		hasBody := body != nil
		if !hasBody {
			startTimer()
		}
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			Got1xxResponse: func(int, textproto.MIMEHeader) error {
				started.Store(true)
				stopTimer()
				return nil
			},
			// The response has begun: from here the timer may not cancel
			// the stream, or a late failed ping would cut off a body whose
			// headers RoundTrip is about to return.
			GotFirstResponseByte: stopTimer,
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				// Upload time never consumes the header wait. The mutex also
				// prevents a late write callback arming after headers arrived.
				if info.Err == nil && hasBody {
					startTimer()
				}
			},
		})
		attempt := req.Clone(ctx)
		// Each attempt sees the body through its own view, so a ClientConn
		// that refuses the stream before writing it (and closes the body as
		// it does on every exit) leaves the body whole for the next copy.
		var view *replicaAttemptBody
		if body != nil {
			view = &replicaAttemptBody{src: body}
			attempt.Body = view
		}
		// Only this loop may reproduce a body. ClientConn itself has no retry
		// loop; never expose GetBody to a lower transport or an upgrade helper.
		attempt.GetBody = nil
		if t.beforeAttempt != nil {
			t.beforeAttempt(box)
		}
		resp, reach, err := t.hub.replicaRoundTrip(channel, attempt)
		if t.afterRoundTrip != nil {
			t.afterRoundTrip(ctx)
		}
		bodyRead := view != nil && view.read.Load()
		// A body read at all means the headers went first: never "not
		// written", whatever the transport said.
		if reach == reachNotWritten && bodyRead {
			reach = reachMaybe
		}
		// R26: a stream the box refused unprocessed may be sent to another
		// copy whatever its method; only its body, if the hub sent part of
		// it, needs a fresh copy (getBody).
		dispatched = reach == reachMaybe
		consumed = reach == reachMaybe || bodyRead
		anyDispatched = anyDispatched || dispatched
		owned = owned || consumed
		stopTimer()
		// Headers already returned by RoundTrip win even if cancellation
		// raced them. Never turn a successful response into a proxy 502.
		if err == nil {
			if rw, ok := resp.Body.(io.ReadWriteCloser); ok {
				resp.Body = &replicaResponseConn{ReadWriteCloser: rw, cancel: cancel}
			} else {
				resp.Body = &replicaResponseBody{ReadCloser: resp.Body, cancel: cancel}
			}
			return resp, nil
		}
		// A returned response ends retry authority even on an error path.
		// No status, including 500 or 101, is failover.
		responseStarted := started.Load() || resp != nil
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		cancel()
		last = err
		if consumed && body != nil {
			body.Close()
		}
		// R22: a copy whose connection is gone or refusing streams leaves
		// the set on this failure, not on the later channel-close cleanup;
		// so does one that refused the stream (R26, R27: its box is
		// draining or its app is down). Any other failure (a reset stream,
		// an invalid header) is left to the health probes.
		// A copy that failed its liveness ping leaves the set too (#1777).
		// Check that first: its stalled PING may hold the connection's
		// write lock, and asking the connection's state would then wait
		// until pingLoop reaps it, holding up the re-send.
		// The eject is held against the pinged connection, so a copy that
		// reconnected meanwhile keeps its place (EjectConn).
		if probeFailed.Load() && probedGen.Load() != 0 {
			t.p.EjectConn(t.host, box, probedGen.Load())
		} else if reach == reachRefused || t.hub.replicaChannelLost(channel) {
			t.p.Eject(t.host, box)
		}
		if !replicas.RetryAllowed(req.Method, dispatched, responseStarted) {
			return nil, &replicaUnrepeatedError{last}
		}
		// A refused stream can spend an upload the hub cannot rewind.
		// No app received it, so let the client retry (503), even with
		// a healthy peer. Never give that advice after uncertain delivery.
		if !anyDispatched && consumed && body != nil && getBody == nil {
			return nil, errReplicaUnavailable
		}
	}
	if !anyDispatched && len(t.p.Live(t.host)) == 0 {
		return nil, errReplicaUnavailable
	}
	return nil, last
}

func (t *replicaTransport) copyAlive(ctx context.Context, channel string) (uint64, error) {
	if t.alive != nil {
		return t.alive(ctx, channel)
	}
	return t.hub.pingReplica(ctx, channel)
}

// replicaReplayableBody is the body the attempts send, and how to make a
// fresh copy of it (nil when none can be made), so that a stream a box
// refuses after the hub has sent part of the body can still go to another
// copy (R26). The transport never reads a client's body itself: a body it
// may replay arrives already whole, read under bufferBody's bounds by the
// set's body admission (replicaBodyProxy), with a GetBody over that copy.
// Any other body (larger than replayBodyLimit, region HA §25's H2 bound for
// a replayable forward, or of unknown length) streams as before, and an
// attempt that spent part of it is never repeated.
func replicaReplayableBody(req *http.Request) (io.ReadCloser, func() (io.ReadCloser, error)) {
	return replicaBody(req.Body), req.GetBody
}

// replicaBodyProxy is a replica set's proxy behind its body admission
// (hunt H5-M5, O4 round 3): bufferBody, with replay, reads a body the set
// may send to a second copy (a login, or a known length up to
// replayBodyLimit) whole before the proxy runs, bounded in size, time and
// per client, and hands the copy on as the request's GetBody, which the
// transport replays from (replicaReplayableBody). Any other body streams.
// Reload installs it around every ArmReplica entry's proxy.
//
// Hub HA §3.4: before it reads anything, the admission waits (awaitCopy)
// for the set to have somewhere to send the request, so a request held
// while the edge warms up has none of its body read, and one that still
// finds no copy is refused (unavailable, the proxy's own answer) with none
// read. This is the request's only warm-up hold: the transport selects
// again after the body is buffered and refuses at once if the copy has
// gone since.
type replicaBodyProxy struct {
	e    *Edge
	next http.Handler
	// t and unavailable, when set, are the replica proxy's transport and
	// error handler: the warm-up wait and the refusal above.
	t           *replicaTransport
	unavailable func(http.ResponseWriter, *http.Request, error)
}

func (p replicaBodyProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.t != nil && p.unavailable != nil && !p.t.awaitCopy(r.Context()) {
		p.unavailable(w, r, errReplicaUnavailable)
		return
	}
	whole, ok := p.e.bufferBody(w, r, true)
	if !ok {
		return
	}
	if whole != nil && len(whole.b) > 0 {
		r.GetBody = func() (io.ReadCloser, error) { return whole.reader(), nil }
	}
	p.next.ServeHTTP(w, r)
}

// newReplicaBodyProxy is the body admission Reload installs in front of a
// replica set's proxy (next, the handler that ends at rp): the warm-up
// wait and refusal use rp's transport and error handler.
func newReplicaBodyProxy(e *Edge, next http.Handler, rp *httputil.ReverseProxy) replicaBodyProxy {
	bp := replicaBodyProxy{e: e, next: next}
	if rp != nil {
		bp.t, bp.unavailable = rp.Transport.(*replicaTransport), rp.ErrorHandler
	}
	return bp
}

// awaitCopy reports whether the set has somewhere to send a request: a
// live copy, or its handoff box while no copy has risen (R23). With
// neither, it first holds the request while the edge warms up (hub HA spec
// §3.4), the request's one hold, and asks again. It reads no request body.
func (t *replicaTransport) awaitCopy(ctx context.Context) bool {
	incarnation := ""
	if t.handoff != nil {
		incarnation = t.handoff.incarnation
	}
	ready := func() bool {
		live, risen := t.p.Select(t.host, incarnation)
		return len(live) > 0 || (t.handoff != nil && !risen)
	}
	return t.warm.hold(ctx, t.host, ready) || ready()
}

// handoffRoundTrip serves a request through the forward row the set
// replaced (R23): to that row's own box only, as an authoritative forward
// row would, with no other copy to retry on. The box keeps the copy that was
// serving the host running, so the conversion drops nothing while the set's
// copies wait for their first passing health check.
func (t *replicaTransport) handoffRoundTrip(req *http.Request) (*http.Response, error) {
	h := t.handoff
	channel := h.fleet + "/" + h.box
	if t.hub.channel(channel) == nil {
		return nil, errReplicaUnavailable
	}
	if o := outcomeFrom(req); o != nil {
		o.replicaBox = h.box
		o.replicaAttempts = 1
	}
	// The body admission's copy (replicaBodyProxy) is for the set's own
	// attempts: never expose GetBody to a lower transport.
	if req.GetBody != nil {
		req = req.WithContext(req.Context())
		req.GetBody = nil
	}
	return t.hub.transportFor(channel).RoundTrip(req)
}

// replicaHandoff is the forward row a replica set replaced on this hub
// (R23). A copies raise rewrites the hub's single-box forward row into the
// set's route, and every copy of the new set starts unhealthy until it
// passes two probes; a copy's probe passes only once its own box has the
// set's row, which can take several seconds. Until some copy of the set has
// passed its health check, the old row stays authoritative: its box (the
// one already serving the host, which the set keeps) serves every request.
// Once a copy has passed, the set is authoritative for good, even if every
// copy later fails. Reload carries the handoff from map to map, for the
// same host, tenancy, incarnation and box, and drops it once a copy has
// risen.
type replicaHandoff struct {
	fleet, box, incarnation string
}

// replicaHandoffFor is the handoff for set route t, whose fleet arm is
// served, given the host's entry in the map being replaced (prev, had).
// Only the host's own entry counts, never an alias of another host.
func replicaHandoffFor(t registry.Route, served FleetServed, prev upstream, had bool, p *replicaProber) *replicaHandoff {
	if !had || prev.route.Host != t.Host || prev.tenancy.Account != served.Account || prev.tenancy.App != served.App || prev.tenancy.Fleet != served.Fleet {
		return nil
	}
	var box string
	switch prev.tenancy.Arm {
	case ArmForward, ArmFleet:
		box, _ = fleetBoxOf(prev.route)
	case ArmReplica:
		if prev.handoff == nil || prev.handoff.incarnation != t.ReplicaIncarnation {
			return nil
		}
		box = prev.handoff.box
	default:
		return nil
	}
	if box == "" || !t.ReplicaContains(box) || p.Risen(t.Host, t.ReplicaIncarnation) {
		return nil
	}
	return &replicaHandoff{fleet: served.Fleet, box: box, incarnation: t.ReplicaIncarnation}
}

// replicaAttemptBody is one attempt's view of the request body. Close is
// passed on only once the attempt has started reading: a ClientConn closes
// the body on every exit, and on a stream refused before its headers were
// written (R22) that close must not spend a body the next copy still needs.
// A body nobody read is closed by the transport's own cleanup, or by the
// server when the request ends.
type replicaAttemptBody struct {
	src  io.ReadCloser
	read atomic.Bool
}

func (b *replicaAttemptBody) Read(p []byte) (int, error) {
	b.read.Store(true)
	return b.src.Read(p)
}

func (b *replicaAttemptBody) Close() error {
	if b.read.Load() {
		return b.src.Close()
	}
	return nil
}

// A one-shot wrapper hides optional replay interfaces and closes once even
// when the h2 writer and the failed-attempt cleanup finish concurrently.
type replicaRequestBody struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (b *replicaRequestBody) Close() error {
	b.once.Do(func() { b.err = b.ReadCloser.Close() })
	return b.err
}
func replicaBody(b io.ReadCloser) io.ReadCloser {
	if b == nil || b == http.NoBody {
		return nil
	}
	return &replicaRequestBody{ReadCloser: b}
}

type replicaResponseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *replicaResponseBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }

type replicaResponseConn struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
}

func (b *replicaResponseConn) Close() error { defer b.cancel(); return b.ReadWriteCloser.Close() }
func (b *replicaResponseConn) CloseWrite() error {
	if c, ok := b.ReadWriteCloser.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return nil
}
