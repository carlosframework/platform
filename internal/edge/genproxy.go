package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"github.com/carlosframework/platform/internal/unixdial"
)

// genproxy.go is the edge half of generations (zero-downtime spec §7.2): a
// reverse proxy for an activator-managed route whose app socket moves from
// one generation to the next. Every request asks the activator for the
// current generation and uses that generation's pool, whose connections all
// reach that generation's socket (dialGen), so the response is attributed to
// the generation that served it. A connection to generation n is never
// reused for n+1, and a generation's idle connections are closed when it
// stops being current.
//
// Used only when the activator's GenerationsOn is true. With it false the
// edge builds unixProxy(t.Socket) exactly as before.

// errNoGeneration is a dial's answer while the route has no current
// generation (between a stop and the next wake). It wraps ENOENT on purpose:
// to dialUnixRetrying it is the same "socket briefly absent" gap a restart
// always had, retried inside the same window, and each retry asks again.
var errNoGeneration = fmt.Errorf("edge: instance has no current generation: %w", syscall.ENOENT)

// dialUnixRetrying is dialUnixWithRetry with the socket resolved per attempt:
// resolve is asked before the first dial and again before every retry, so a
// dial that races a switch lands on the generation that is current by then.
func dialUnixRetrying(ctx context.Context, d *net.Dialer, resolve func() (string, bool)) (net.Conn, error) {
	return dialUnixUntil(ctx, time.Now().Add(localDialHold), d, resolve)
}

// dialUnixUntil is dialUnixRetrying with the hold's deadline given, so a
// test can shorten it without a package global.
func dialUnixUntil(ctx context.Context, deadline time.Time, d *net.Dialer, resolve func() (string, bool)) (net.Conn, error) {
	return retryLocalDial(ctx, deadline, func(actx context.Context) (net.Conn, error) {
		sock, ok := resolve()
		if !ok {
			return nil, errNoGeneration
		}
		return unixdial.Checked(actx, d, sock)
	})
}

// genMovedError is a generation pool's dial giving up: its own socket is
// gone and another generation is current. Only the caller knows whether
// an earlier connection may already have carried the request.
type genMovedError struct{ to GenInfo }

func (e *genMovedError) Error() string {
	return fmt.Sprintf("edge: generation moved to %d while dialling the one before it", e.to.N)
}

// dialGen is a generation pool's dial: own's socket and nothing else, and
// a connection proven to be own's (a shared foreign path is checked
// against the current generation once connected), so every connection in
// the pool is own's and a response through it is attributed to own exactly
// (spec §7.2). The retiring generation still
// accepts until its SIGTERM, which comes after the switch, so a request
// that chose own's pool an instant before the switch is served there. A
// retryable failure is retried inside the usual window while own is still
// current or no generation is; once another one is current, own is gone for
// good and the dial returns genMovedError.
func dialGen(ctx context.Context, d *net.Dialer, src GenSource, host string, own GenInfo) (net.Conn, error) {
	return dialGenUntil(ctx, time.Now().Add(localDialHold), d, src, host, own)
}

// dialGenUntil is dialGen with the hold's deadline given. Like
// retryLocalDial, each attempt runs on a context that ends at the deadline
// and each wait is min(100ms, time left); an attempt the deadline cut
// short gives errHoldExpired.
func dialGenUntil(ctx context.Context, deadline time.Time, d *net.Dialer, src GenSource, host string, own GenInfo) (net.Conn, error) {
	drained := tunnelclient.DrainSignal(ctx)
	stop, waiting, retrying := requestStop(ctx), holdWaits(ctx), retryHook(ctx)
	for {
		actx, cancel := context.WithDeadline(ctx, deadline)
		byStop := attemptUntilStop(actx, cancel, stop)
		conn, err := unixdial.Checked(actx, d, own.Socket)
		cut := actx.Err() != nil // read before cancel, which would also set it
		cancel()
		if err == nil {
			// Spec §7.2 (rev 17): if the generation stops being current
			// before the dial completes, the request is retried against the
			// new current generation. So every new connection is checked
			// once connected: own must still be current. This also covers a
			// foreign row, whose generations share one canonical path, so a
			// connection on it could have reached the replacement. A
			// connection already made (an idle one in own's pool) is not
			// re-checked: the request that chose own's pool sampled own.
			cur, ok := src.ServingGen(host)
			if ok && cur.N == own.N {
				return conn, nil
			}
			conn.Close()
			if ok {
				return nil, &genMovedError{to: cur}
			}
			err = errNoGeneration
			cut = false
		}
		if ctx.Err() != nil {
			return nil, err
		}
		if endedByStop(byStop, err) {
			return nil, &shutdownHoldError{err}
		}
		retryable := isRetryableDialErr(err)
		if !retryable && cutByDeadline(cut, err) {
			return nil, errHoldExpired
		}
		left := time.Until(deadline)
		if !retryable || left <= 0 {
			return nil, err
		}
		if cur, ok := src.ServingGen(host); ok && (cur.N != own.N || cur.Socket != own.Socket) {
			return nil, &genMovedError{to: cur}
		}
		if holdEnded(ctx, src, host) {
			return nil, err
		}
		if stopped(stop) {
			return nil, &shutdownHoldError{err}
		}
		waiting()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop:
			return nil, &shutdownHoldError{err}
		case <-drained:
			// The box began shutting down: the hold ends now (holdEnded).
			return nil, err
		case <-time.After(min(localDialStep, left)):
		}
		// As retryLocalDial: no retry after the shutdown began.
		retrying()
		if stopped(stop) {
			return nil, &shutdownHoldError{err}
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
	}
}

// genPool is one generation's transport and the generation it reaches.
type genPool struct {
	tr  *http.Transport
	gen GenInfo
}

// GenPools is the per-socket-path set of transports, one idle pool per
// generation socket. One set per consumer (the edge has one, scheduled
// delivery has its own) and shared across route reloads, because the pool
// belongs to the generation, not to the table build that first reached it.
type GenPools struct {
	mu   sync.Mutex
	m    map[string]*genPool
	lost lostConns
}

// NewGenPools returns an empty set.
func NewGenPools() *GenPools { return &GenPools{m: map[string]*genPool{}} }

// pool is generation g's pool, made on first use, or false when g is no
// longer the host's current generation. Its dial reaches g's own socket only
// (dialGen). A foreign row reuses its canonical path for every generation
// (plan 1's reading), so a pool found for the path under another generation
// number is replaced, and its idle connections closed.
//
// g was sampled by the caller some time ago. The check against src happens
// under p.mu, and Retire takes the same lock, so a pool is published only for
// a generation that was still current at that instant: if a switch has
// retired g since, either Retire has already run (and this refuses to publish
// a pool nothing would ever remove) or it runs after the publish and removes
// it. The caller samples again on false.
//
// Lock order: p.mu, then whatever lock src.ServingGen takes (the activator's
// own). That is safe because Retire runs from OnGenRetired hooks, which the
// activator calls outside every lock of its own, and ServingGen never calls
// into this set. A GenSource whose ServingGen reached Retire would deadlock.
func (p *GenPools) pool(host string, g GenInfo, src GenSource) (*genPool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, ok := src.ServingGen(host); !ok || cur.N != g.N {
		return nil, false
	}
	if gp, ok := p.m[g.Socket]; ok {
		if gp.gen.N == g.N {
			return gp, true
		}
		gp.tr.CloseIdleConnections()
	}
	gp := &genPool{tr: genTransportFor(host, src, &g), gen: g}
	p.m[g.Socket] = gp
	return gp, true
}

// Retire closes socket's idle connections and forgets its pool. It has the
// shape of GenSource.OnGenRetired's hook. A request still in flight on a
// retired pool finishes; its connection is not reused by anyone after.
func (p *GenPools) Retire(_, socket string) {
	p.mu.Lock()
	gp, ok := p.m[socket]
	delete(p.m, socket)
	p.mu.Unlock()
	if ok {
		gp.tr.CloseIdleConnections()
	}
}

// Len is the number of live pools.
func (p *GenPools) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.m)
}

// genTransportFor builds the transport behind one pool: unixProxy's idle
// bounds, and a dial that reaches own's socket only (dialGen). RoundTrip
// always passes own: a request that finds no current generation waits for
// one (waitServingGen) and then uses that generation's pool. With own nil
// it is a one-shot transport whose dial resolves the socket per attempt.
func genTransportFor(host string, src GenSource, own *GenInfo) *http.Transport {
	dialer := &net.Dialer{}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialUnixRetrying(ctx, dialer, func() (string, bool) { return src.AppSocket(host) })
	}
	if own != nil {
		g := *own
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialGen(ctx, dialer, src, host, g)
		}
	}
	undialled := dial
	dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := undialled(ctx, network, addr)
		if err != nil {
			return nil, &appDialError{err}
		}
		return &appWriteConn{Conn: conn}, nil
	}
	// A byte count can only be attributed to an exclusive borrower.
	// Keep the app hop HTTP/1 even when the incoming tunnel uses HTTP/2.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Protocols:         protocols,
		DialContext:       dial,
		MaxIdleConns:      32,
		IdleConnTimeout:   90 * time.Second,
		DisableKeepAlives: own == nil,
	}
}

// Embed only net.Conn so no optional fast path can bypass Write.
type appWriteConn struct {
	net.Conn
	accepted atomic.Uint64
}

func (c *appWriteConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.accepted.Add(uint64(n)) // includes a short write with an error
	}
	return n, err
}

// On an upgrade the proxy forwards client EOF while it keeps reading
// the app's reply. Closing the write half sends no request bytes.
func (c *appWriteConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return http.ErrNotSupported
}

// appDelivery belongs to one request across all Transport attempts.
// HTTP/1 assigns a connection before writing and finishes a failed
// attempt's writer before redialling (persistConn.mapRoundTripError).
// Keep the counter on the socket and the baseline on the borrower.
type appDelivery struct {
	mu        sync.Mutex
	conn      *appWriteConn
	before    uint64
	reused    bool // conn was a kept-alive one
	uncertain bool
}

func (d *appDelivery) gotConn(info httptrace.GotConnInfo) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Settle the previous connection before replacing its snapshot.
	if !d.zeroWritesLocked() {
		d.uncertain = true
		return
	}
	c, ok := info.Conn.(*appWriteConn)
	if !ok || c == nil {
		d.uncertain = true
		return
	}
	d.conn, d.before, d.reused = c, c.accepted.Load(), info.Reused
}

// zeroWrites reports whether every app connection the request was given
// took none of it, and whether the last of them was a kept-alive one.
func (d *appDelivery) zeroWrites() (none, reused bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.zeroWritesLocked(), d.reused
}

func (d *appDelivery) zeroWritesLocked() bool {
	return !d.uncertain && (d.conn == nil || d.conn.accepted.Load() == d.before)
}

// #1943: refusing a request as unprocessed always requires zero bytes
// accepted on every app connection and an unread body. A generation
// switch requires the same proof, except that a bodyless request may
// also move if replicas.RetryAllowed permits retry after dispatch and
// before any response. A failed redial cannot clear earlier delivery.
// Leaving a dead kept-alive connection (#1942) requires it always.
func (d *appDelivery) unreached(body *heldBody) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.zeroWritesLocked() && (body == nil || !body.wasRead())
}

// genRoundTripper picks the pool of host's current generation for each
// request, stamps the response with the build of the generation whose
// connection carried it, and records that generation on the request's
// outcome for the cache (spec §7.2). A pool's connections are all its own
// generation's (dialGen), so the pool's generation is that generation.
type genRoundTripper struct {
	host  string
	src   GenSource
	pools *GenPools
	// replicated: the route has more than one copy (ManyCopies), so an
	// outside stop of this box's app may end the dial hold (holdEnded).
	replicated bool
	// retiring, for a replicated route, reports whether host's copy is
	// retiring on this box (#511 R28, retiredCopies): its row left the
	// map and the activator's RetireExcept stops its app. nil: never.
	retiring func(string) bool
}

// manyCopiesKey marks a request genRoundTripper sends for a route with
// more than one copy, for the dial hold, which runs in a pool shared by
// every route of the host's generation (holdEnded).
type manyCopiesKey struct{}

// retiringKey carries a replicated request's genRoundTripper.retiring to
// the dial hold (holdEnded), for the same reason as manyCopiesKey.
type retiringKey struct{}

// genRetries bounds how often one request is sent again after its
// generation moved under it.
const genRetries = 2

// genStaleRetries bounds how often one request goes back to choosing a
// generation because the one it chose was no longer current when its pool was
// asked for. That is not a dial attempt, so it does not use genRetries, but a
// source that keeps switching must not hold the request forever.
const genStaleRetries = 3

// genDeadConns bounds how often one request leaves a kept-alive connection
// that took none of it. A pool keeps at most two idle connections to its app
// (http.DefaultMaxIdleConnsPerHost), so the third try is a fresh one unless
// other requests return theirs meanwhile. A fresh connection that fails is
// never left. Each move allocates a request struct and a heldBody, and holds
// nothing of the body.
const genDeadConns = 3

func (t *genRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	// The generation is chosen, and any switch retried, before a byte of the
	// body is consumed (spec §7.2, rev 17). The transport gets the body
	// behind heldBody: it reads it only once it is writing the request on a
	// connection dialGen has proven to be the chosen generation's, and a
	// Close it makes after a failed dial is held. So a dial that finds the
	// generation moved leaves the body untouched, and the request goes again
	// on the current generation's pool, a streaming POST with no GetBody
	// included.
	if t.replicated {
		ctx := context.WithValue(req.Context(), manyCopiesKey{}, true)
		if t.retiring != nil {
			ctx = context.WithValue(ctx, retiringKey{}, t.retiring)
		}
		req = req.WithContext(ctx)
	}
	var delivery appDelivery
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: delivery.gotConn,
	}))
	var hb *heldBody
	if req.Body != nil && req.Body != http.NoBody {
		hb = &heldBody{rc: &bodyCloser{ReadCloser: req.Body}}
		req.Body = hb // on the copy WithContext made
	}
	dead := 0 // kept-alive connections this request has left
	// lost marks err as the end of a request whose app connection failed.
	lost := func(err error) error {
		none, _ := delivery.zeroWrites()
		return &appConnError{error: err, sent: !none, bodyFailed: hb != nil && hb.failed()}
	}
	notReached := func(err error) error {
		if dead > 0 {
			err = lost(err)
		}
		if delivery.unreached(hb) {
			return &appNotReachedError{err}
		}
		return err
	}
	for attempt, stale := 0, 0; ; {
		g, ok := t.src.ServingGen(t.host)
		if !ok {
			// No current generation (between a stop and the next wake): wait
			// for one inside the dial's retry window, then take the normal
			// path, so the response is attributed to the generation that
			// serves it and its connection passes dialGen's check (spec §7.2).
			g, ok = waitServingGen(req.Context(), t.src, t.host)
			if !ok {
				if hb != nil {
					hb.release()
				}
				if stopped(requestStop(req.Context())) {
					// The edge's shutdown ended the wait (#1388).
					return nil, notReached(&shutdownHoldError{errNoGeneration})
				}
				return nil, notReached(errNoGeneration)
			}
		}
		gp, ok := t.pools.pool(t.host, g, t.src)
		if !ok {
			// g was retired between the choice and the pool: choose again.
			if stale++; stale > genStaleRetries {
				if hb != nil {
					hb.release()
				}
				if cur, ok := t.src.ServingGen(t.host); ok {
					return nil, notReached(&genMovedError{to: cur})
				}
				return nil, notReached(errNoGeneration)
			}
			continue
		}
		resp, err := gp.tr.RoundTrip(req)
		if err != nil && hb != nil {
			// The attempt is over: from here it can take nothing from the
			// body, so unread stays unread. A next attempt gets a request
			// and a reader of its own, since net/http may hold on to this
			// one's after RoundTrip returns (its probe of an unknown-length
			// body reads in another goroutine).
			if next, ok := hb.next(); ok {
				hb = next
				req = req.WithContext(req.Context())
				req.Body = hb
			}
		}
		var moved *genMovedError
		if errors.As(err, &moved) && attempt < genRetries &&
			(delivery.unreached(hb) || (hb == nil && replicas.RetryAllowed(req.Method, true, false))) {
			attempt++
			continue
		}
		if err != nil {
			var dialErr *appDialError
			if errors.As(err, &dialErr) {
				if hb != nil {
					hb.release()
				}
				return nil, notReached(err)
			}
			// #1942: an app closes its idle connections when it likes, and a
			// request can be given one an instant after. That connection
			// took no byte and the body is unread, so the request goes to
			// the current generation on another one, with the dial hold any
			// request has. An upgrade is left as it was.
			_, reused := delivery.zeroWrites()
			upgrade := req.Header.Get("Upgrade") != ""
			if reused && dead < genDeadConns && !upgrade && req.Context().Err() == nil && delivery.unreached(hb) {
				dead++
				continue
			}
			if hb != nil {
				hb.release()
			}
			if dead == 0 { // notReached marks a moved one
				err = lost(err)
			}
			if upgrade {
				return nil, err
			}
			return nil, notReached(err)
		}
		if dead > 0 {
			t.pools.lost.note(func(n *lostCounts) { n.moved++ })
		}
		if hb != nil {
			hb.settle()
		}
		// X-Carlos-Version names the build of the generation that served the
		// request, not the registry's Version (spec §7.2). Set, not Add: the
		// platform's voice on this header is the only one.
		if gp.gen.Build != "" {
			resp.Header.Set("X-Carlos-Version", gp.gen.Build)
		}
		noteServedGen(req, t.host, gp.gen.N)
		return resp, nil
	}
}

// waitServingGen waits, within the dial's localDialHold window and ctx, for
// host to have a current generation, asking every 100 ms.
func waitServingGen(ctx context.Context, src GenSource, host string) (GenInfo, bool) {
	deadline := time.Now().Add(localDialHold)
	drained := tunnelclient.DrainSignal(ctx)
	stop, waiting := requestStop(ctx), holdWaits(ctx)
	for {
		if g, ok := src.ServingGen(host); ok {
			return g, true
		}
		if time.Now().After(deadline) || holdEnded(ctx, src, host) || stopped(stop) {
			return GenInfo{}, false
		}
		waiting()
		select {
		case <-ctx.Done():
			return GenInfo{}, false
		case <-stop:
			return GenInfo{}, false
		case <-drained:
			return GenInfo{}, false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// holdEnded reports whether a hold waiting for host's app (dialGenUntil's
// dial retries, waitServingGen's wait for a generation) must end now
// rather than at localDialHold (#511 R27, review rounds 2 and 3): ctx is a
// fleet tunnel stream nothing has been written to, and
//   - its box's tunnel drain has begun, for any row: the box is going
//     away (both holds also wait on the drain's signal, so this ends them
//     at once); or
//   - host's app was stopped from outside the activator (src's
//     StoppedOutside), only for a route with more than one copy
//     (manyCopiesKey), where another copy can serve; within one step. A
//     single-copy row keeps the whole hold, so an app the activator
//     restarts inside it still serves the request; or
//   - host's copy is retiring on this box (#511 R28, review round 1),
//     only for a route with more than one copy, within one step: a
//     request that chose the route before Reload dropped it dials after
//     RetireExcept stopped its app, and the app will not come back.
//
// If appDelivery proves non-delivery, refuseUnreachedApp refuses the
// request unprocessed: drill 3's box exited about
// 1.15 s after its SIGTERM, well inside the 13 s hold. Any other request
// holds as before.
func holdEnded(ctx context.Context, src GenSource, host string) bool {
	if !tunnelclient.Refusable(ctx) {
		return false
	}
	if tunnelclient.Draining(ctx) {
		return true
	}
	if many, _ := ctx.Value(manyCopiesKey{}).(bool); !many {
		return false
	}
	if retiring, _ := ctx.Value(retiringKey{}).(func(string) bool); retiring != nil && retiring(host) {
		return true
	}
	so, ok := src.(interface{ StoppedOutside(string) bool })
	return ok && so.StoppedOutside(host)
}

// errAttemptOver is what an attempt that is over reads from the body.
var errAttemptOver = errors.New("edge: this attempt at the request is over")

// heldBody is one attempt's hold on a request body. The transport reads a
// body only while it writes the request on a dialled connection, and closes
// it on any error, including a dial that never connected. Until the first
// Read, that Close is held, so the same body can go again on another
// connection (next). After it, Close passes through as usual.
type heldBody struct {
	rc io.ReadCloser

	mu     sync.Mutex
	read   bool // the source was asked for a byte
	broken bool // the source failed
	over   bool // next has handed the source on
	closed bool // a Close is held
	kept   bool // there will be no next attempt: Close passes through
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.over {
		b.mu.Unlock()
		return 0, errAttemptOver
	}
	b.read = true
	b.mu.Unlock()
	n, err := b.rc.Read(p)
	if err != nil && err != io.EOF {
		b.mu.Lock()
		b.broken = true
		b.mu.Unlock()
	}
	return n, err
}

func (b *heldBody) Close() error {
	b.mu.Lock()
	if b.over || !b.read && !b.kept {
		b.closed = true
		b.mu.Unlock()
		return nil // the body may still be sent
	}
	b.mu.Unlock()
	return b.rc.Close()
}

// next ends this attempt and returns the body for another, or false when
// this one began to read it. A Read that comes after next touches nothing,
// and one that came before means false, so no two attempts share a byte.
func (b *heldBody) next() (*heldBody, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.read {
		return nil, false
	}
	b.over = true
	return &heldBody{rc: b.rc}, true
}

// settle ends the hold: the app has answered this attempt, so a Close the
// transport has made, or makes from now on, closes the body.
func (b *heldBody) settle() {
	b.mu.Lock()
	b.kept = true
	closed := b.closed
	b.mu.Unlock()
	if closed {
		b.release()
	}
}

func (b *heldBody) wasRead() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

// failed reports whether the body itself broke off.
func (b *heldBody) failed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.broken
}

// release closes the body for good: the request has finished with an error.
func (b *heldBody) release() { _ = b.rc.Close() }

// bodyCloser closes a request body at most once, whichever of its attempts,
// the transport's late writer and release asks.
type bodyCloser struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (c *bodyCloser) Close() error {
	c.once.Do(func() { c.err = c.ReadCloser.Close() })
	return c.err
}

// lostConns counts what became of requests whose app connection failed
// under them, each once by how it ended, and logs the counts at most once a
// window: numbers only.
type lostConns struct {
	every time.Duration        // 0: a minute
	logf  func(string, ...any) // nil: log.Printf

	mu  sync.Mutex
	n   lostCounts
	due bool
}

type lostCounts struct{ moved, unsent, partSent int }

func (l *lostConns) window() time.Duration {
	if l.every > 0 {
		return l.every
	}
	return time.Minute
}

func (l *lostConns) note(count func(*lostCounts)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	count(&l.n)
	if !l.due {
		l.due = true
		time.AfterFunc(l.window(), l.flush)
	}
}

func (l *lostConns) flush() {
	l.mu.Lock()
	n := l.n
	l.n, l.due = lostCounts{}, false
	l.mu.Unlock()
	logf := l.logf
	if logf == nil {
		logf = log.Printf
	}
	logf("edge: app connections lost under a request in the last %v: %d served on another connection, %d answered 502 with nothing sent, %d answered 502 after part was sent",
		l.window(), n.moved, n.unsent, n.partSent)
}

// failed counts a request answered 502 because its app connection failed.
// A visitor who left, or whose own body broke off, is not one, nor is a
// hold the edge's own shutdown ended (defaultProxyError answers that).
func (l *lostConns) failed(r *http.Request, err error) {
	var ce *appConnError
	if !errors.As(err, &ce) || ce.bodyFailed || r.Context().Err() != nil || errors.Is(err, errShutdownHold) {
		return
	}
	l.note(func(n *lostCounts) {
		if ce.sent {
			n.partSent++
		} else {
			n.unsent++
		}
	})
}

// appSocketProxy is unixProxy for an activator-managed route with
// generations on: the same Rewrite, Host preservation, upgrade pass-through
// and error handler, over genRoundTripper instead of one fixed socket.
func appSocketProxy(host string, src GenSource, pools *GenPools) *httputil.ReverseProxy {
	return appSocketProxyFor(host, src, pools, false, nil)
}

// appSocketProxyFor is appSocketProxy for a route with more than one copy
// when replicated (ManyCopies): an outside stop of this box's app (#511
// R27, review round 3), or the copy retiring on this box (retiring, R28
// review round 1), may then end the dial hold and refuse the request.
func appSocketProxyFor(host string, src GenSource, pools *GenPools, replicated bool, retiring func(string) bool) *httputil.ReverseProxy {
	if !replicated {
		retiring = nil
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			setForwarded(pr)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "carlos" // placeholder; the unix dialer ignores it
			pr.Out.Host = pr.In.Host   // backend sees the real hostname
			scrubInboundPurgeHeader(pr)
		},
		Transport: &genRoundTripper{host: host, src: src, pools: pools, replicated: replicated, retiring: retiring},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if refuseUnreachedApp(r, host, src, replicated, retiring, err) {
				return
			}
			pools.lost.failed(r, err)
			defaultProxyError(proxyCause)(w, r, err)
		},
	}
}

// appDialError is a failure to connect to an app's socket: nothing of the
// request was written on that connection.
type appDialError struct{ error }

func (e *appDialError) Unwrap() error { return e.error }

// appConnError ends a request whose app connection failed under it: the
// failure of that connection, or of whatever was tried after it. sent: an
// app connection took some of the request.
type appConnError struct {
	error
	sent       bool
	bodyFailed bool // the request's own body broke off
}

func (e *appConnError) Unwrap() error { return e.error }

// appNotReachedError is a generation round trip that failed before any of
// the request reached the app (#511 R27): no current generation, a
// generation that moved, a dial that failed, or a connection that did
// before it took a byte, with non-delivery established by appDelivery.
type appNotReachedError struct{ error }

func (e *appNotReachedError) Unwrap() error { return e.error }

// refuseUnreachedApp refuses r's fleet tunnel stream unprocessed (#511
// R27), instead of the proxy's 502, when the app never got the request
// (appNotReachedError) and either the box's shutdown has begun (its
// tunnel drain), or, for a route with more than one copy (replicated),
// the host's app last ended without the activator asking it to (src's
// StoppedOutside) or its copy is retiring on this box (retiring, #511 R28
// review round 1: RetireExcept stopped the app). The hub then sends the
// request to another copy, or, for a single-copy row, answers its 503.
// Anything else is answered as before.
func refuseUnreachedApp(r *http.Request, host string, src GenSource, replicated bool, retiring func(string) bool, err error) bool {
	var nr *appNotReachedError
	if !errors.As(err, &nr) {
		return false
	}
	so, _ := src.(interface{ StoppedOutside(string) bool })
	gone := so != nil && so.StoppedOutside(host) || retiring != nil && retiring(host)
	return RefuseBeforeApp(r, replicated && gone)
}

// AppSocketProxy is appSocketProxy for callers outside this package: the
// scheduled-work deliverer in internal/host, which must reach the current
// generation the same way the edge does (spec §7.1) without the edge's
// cache, compression or usage layers.
func AppSocketProxy(host string, src GenSource, pools *GenPools) http.Handler {
	return appSocketProxy(host, src, pools)
}
