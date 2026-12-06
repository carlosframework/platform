package edge

// The fixed box's ingress drain, the edge's half (W6 spec §4.2 steps 1
// and 3, §4.3): keep serving with Connection: close while the load
// balancer withdraws the box, then close the public listeners gracefully
// (a hub keeps them open and drains only what it had admitted:
// keepIngressOpen). The driver is internal/host's ingress drain; nothing
// here runs unless it asks. It shares connDrain with §25's connection drain (its
// Connection: close switch, its request tracking and bound) but never its
// barrier, and the two refuse each other.

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"sync"
	"time"
)

// ErrConnectionDrainOn refuses the ingress drain while §25's connection
// drain is on.
var ErrConnectionDrainOn = errors.New("ingress drain: a region HA connection drain is on")

// ErrIngressDrainOn refuses §25's connection drain while the ingress
// drain is on.
var ErrIngressDrainOn = errors.New("connection drain: an ingress drain is on")

// ErrNoPublicListeners is step 3 on an edge with no public server
// registered: dev mode's plain HTTP listener is not one, so there is
// nothing for the ingress drain to close, and it must not report the
// listeners closed.
var ErrNoPublicListeners = errors.New("ingress drain: no public listener is registered (dev mode's plain HTTP listener is not drained)")

// IngressClose is what step 3 did, for the drain's report.
type IngressClose struct {
	// HeldClosed: edge-held streams closed at the start of the wait.
	HeldClosed int
	// Finished: requests that finished during the wait. On a hub, only
	// those of the drain cohort (admitted before step 3 began).
	Finished int
	// Closed: requests still running at the bound, whose contexts were
	// cancelled and connections closed. On a hub, only the cohort's, and
	// a connection a newer request shares stays open.
	Closed int
	// KeptListening: the edge is a hub (tunnels enabled) and kept its
	// public listeners open (hub HA spec §3.2, S0); they close at SIGTERM.
	KeptListening bool
}

// BeginIngressDrain is step 1's edge half: from now every response on
// both public listeners says Connection: close, so each HTTP/1 connection
// carries at most one more request and HTTP/2 connections get a graceful
// GOAWAY. Nothing is refused (no barrier) and keep-alives are left alone
// (§25 owns them). The health answer is failed elsewhere (lbhealth).
// Calling it again does nothing more.
func (e *Edge) BeginIngressDrain() error {
	d := &e.conns
	d.mu.Lock()
	defer d.mu.Unlock()
	return e.startIngressLocked()
}

// startIngressLocked turns the ingress drain on, under e.conns.mu: the
// same lock §25's transitions hold, so neither interleaves with the other.
func (e *Edge) startIngressLocked() error {
	if e.conns.barrier {
		return ErrConnectionDrainOn
	}
	e.conns.ingress = true
	e.conns.draining.Store(true)
	e.plain.draining.Store(true)
	return nil
}

// plainTracked wraps :80's handler (the ACME HTTP-01 challenge and the
// redirect) in e.plain, so its requests take part in the ingress drain:
// Connection: close in step 1, counted, cut and joined in step 3. e.plain
// is never §25's: its barrier is never closed, so nothing is refused here
// and DrainConnections neither waits for nor counts :80.
func (e *Edge) plainTracked(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, _ := e.plain.track(w, r)
		defer done()
		h.ServeHTTP(w, r)
	})
}

// publicServers builds the edge's two public servers: :443 serving
// https (the edge itself in production) and :80 serving challenge
// through plainTracked. The caller registers both with e.conns.serve
// after any other ConnContext (the hairpin, then on an armed edge the
// PROXY protocol wrap, wrapProxyIngress) is set. The wrap puts its
// no-client gate outside both handlers, so on a connection with no client
// address :80's health check never reaches plainTracked or the challenge.
//
// ReadHeaderTimeout guards the public front door against Slowloris-style
// slow-header connection exhaustion, and publicIdleTimeout closes the
// connections that sit idle between requests. No ReadTimeout/WriteTimeout:
// those would break long uploads, edge-held streams (#432) and long-lived
// proxied WebSockets (#471). A request whose body the edge must wait on
// before it can act gets its own deadline instead, on that request alone:
// the gate's login form (readLoginBody), the burst notice and the HA
// control paths.
func (e *Edge) publicServers(https, challenge http.Handler, tlsCfg *tls.Config, httpAddr, httpsAddr string) (httpsSrv, httpSrv *http.Server) {
	httpSrv = &http.Server{Addr: httpAddr, Handler: e.plainTracked(challenge), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: publicIdleTimeout}
	httpsSrv = &http.Server{Addr: httpsAddr, Handler: https, TLSConfig: tlsCfg, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: publicIdleTimeout}
	return httpsSrv, httpSrv
}

// publicIdleTimeout is how long a server the edge exposes (:80, :443, the
// dev listener, the devbox listener and the edge-local door) keeps a
// connection with no request on it: an HTTP/1.1 keep-alive connection
// between requests, or an HTTP/2 connection with no open stream. With
// IdleTimeout and ReadTimeout both zero, net/http keeps such a connection,
// its goroutine and its TLS state for as long as the client likes;
// ReadHeaderTimeout starts only at the next request's first byte. It never
// touches a request in flight, an edge-held stream (an open request) or a
// hijacked connection (WebSockets, tunnels), so it is safe where
// ReadTimeout and WriteTimeout are not.
//
// It must stay under the idle timeout of the region NLB in front of a
// fixed edge: AWS's TCP default of 350 s, since the listeners in
// infra/modules/region-host/ingress set no tcp_idle_timeout_seconds. The
// edge then closes first, with a FIN the client sees, instead of the NLB
// forgetting the flow and the client's next request on it getting a reset.
// It is also above the 90 s IdleConnTimeout of the edge's own backhaul
// client, so a box-to-box hop's pool drops a connection before the far
// edge does.
const publicIdleTimeout = 120 * time.Second

// CloseIngress is step 3's edge half: close the public listeners
// gracefully, waiting up to wait (the connection wait).
//
//  1. The edge-held streams still open here are closed at an event
//     boundary, so they do not hold the wait.
//  2. Both registered servers are shut down together (http.Server.Shutdown
//     with the wait's context): no new connections, idle ones closed,
//     GOAWAY on HTTP/2, dispatched requests waited for. A connection whose
//     request headers are incomplete is closed without an answer (§3's
//     refusal, Go's behaviour).
//  3. It then waits, within the same bound, for the tracked requests on
//     both listeners that Shutdown does not wait for (hijacked connections
//     such as WebSockets). Long responses are not singled out early.
//  4. At the bound, or when ctx ends, what is still running on either
//     listener is cancelled and its connection closed, as DrainConnections
//     does, and both servers are closed; then the cut requests are joined
//     within drainJoinBound and within ctx, or it fails with
//     ErrDrainNotIdle. ctx bounds the whole step: the driver's deadline
//     for step 3 holds even when the join would run longer.
//
// It starts the ingress drain if BeginIngressDrain has not, and refuses
// with ErrConnectionDrainOn while §25's drain is on. With no public server
// registered it closes nothing and fails with ErrNoPublicListeners. The SIGTERM shutdown
// that follows finds both servers shut and returns at once.
//
// A hub (tunnels enabled) keeps its listeners open instead: see
// keepIngressOpen.
func (e *Edge) CloseIngress(ctx context.Context, wait time.Duration) (IngressClose, error) {
	var out IngressClose
	e.conns.mu.Lock()
	if err := e.startIngressLocked(); err != nil {
		e.conns.mu.Unlock()
		return out, err
	}
	srvs := append([]*http.Server(nil), e.conns.servers...)
	e.conns.mu.Unlock()
	if len(srvs) == 0 {
		return out, ErrNoPublicListeners
	}
	listeners := []*connDrain{&e.conns, &e.plain}
	if e.tunnels != nil {
		return e.keepIngressOpen(ctx, wait, srvs, listeners), nil
	}
	endedBefore := make([]uint64, len(listeners))
	for i, d := range listeners {
		d.mu.Lock()
		endedBefore[i] = d.ended
		d.mu.Unlock()
	}

	out.HeldClosed = e.closeAllHeld()
	wctx, wcancel := context.WithTimeout(ctx, wait)
	defer wcancel()
	var wg sync.WaitGroup
	for _, s := range srvs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Shutdown(wctx)
		}()
	}
	wg.Wait()
	idle := true
	for _, d := range listeners {
		if !d.waitIdle(wctx.Done()) {
			idle = false
		}
	}

	for i, d := range listeners {
		d.mu.Lock()
		out.Finished += int(d.ended - endedBefore[i])
		d.mu.Unlock()
		if !idle {
			out.Closed += d.cut()
		}
	}
	// Connections Shutdown was still waiting for at the bound that carry
	// no tracked request (headers still arriving) close here. After a
	// Shutdown that finished this closes nothing.
	for _, s := range srvs {
		_ = s.Close()
	}
	if idle {
		return out, nil
	}
	jctx, jcancel := context.WithTimeout(ctx, drainJoinBound)
	defer jcancel()
	for _, d := range listeners {
		if !d.waitIdle(jctx.Done()) {
			return out, ErrDrainNotIdle
		}
	}
	return out, nil
}

// keepIngressOpen is step 3 on a hub (hub HA spec §3.2, S0). Other edges
// send it hops for its fleets' hosts, which do not depend on the tenant
// units that stop next, so it keeps accepting through the wait rather
// than refusing every hop for 30 s:
//
//  1. The drain cohort is what each listener has admitted so far; the
//     ingress drain's Connection: close is already on, so every newer
//     response closes its connection (a GOAWAY on HTTP/2).
//  2. Keep-alives are turned off on the public servers (idle connections
//     close) instead of shutting them down, and the edge-held streams
//     still open here are closed at an event boundary.
//  3. It waits up to wait, or until ctx ends, for the cohort only.
//  4. What is left of both cohorts is cut (cutBefore): its stream ended
//     (read and write deadlines; an HTTP/2 stream is reset), its context
//     cancelled, its connection closed unless a newer request shares it.
//     Then both are joined under one deadline: drainJoinBound, within
//     ctx. Newer requests are left to SIGTERM's drain, so one admitted
//     just before the bound is not cut at once.
//
// The servers are not closed: they close at SIGTERM, as on a box without
// W6. Nothing fails it: a cut request still running after the join is
// SIGTERM's too.
func (e *Edge) keepIngressOpen(ctx context.Context, wait time.Duration, srvs []*http.Server, listeners []*connDrain) IngressClose {
	out := IngressClose{KeptListening: true}
	limits := make([]uint64, len(listeners))
	cohorts := make([]int, len(listeners))
	for i, d := range listeners {
		limits[i], cohorts[i] = d.cohort()
	}
	for _, s := range srvs {
		s.SetKeepAlivesEnabled(false)
	}
	out.HeldClosed = e.closeAllHeld()
	wctx, wcancel := hubWaitBound(ctx, wait)
	defer wcancel()
	for i, d := range listeners {
		d.waitIdleBefore(limits[i], wctx.Done())
	}
	// Both cohorts are cut before either is joined, and the join has one
	// deadline, within ctx: a handler stuck on one listener does not delay
	// the other's cut, and step 3 still ends inside the driver's
	// deadline.
	for i, d := range listeners {
		cut := d.cutBefore(limits[i])
		out.Closed += cut
		out.Finished += cohorts[i] - cut
	}
	if out.Closed == 0 {
		return out
	}
	jctx, jcancel := context.WithTimeout(ctx, drainJoinBound)
	defer jcancel()
	for i, d := range listeners {
		d.waitIdleBefore(limits[i], jctx.Done())
	}
	return out
}

// hubWaitBound is keepIngressOpen's connection wait: wait from now,
// within ctx. A test seam.
var hubWaitBound = func(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, wait)
}

// listenerFailed is whether a public serve loop ended in error. Shutdown
// and Close (step 3, SIGTERM) end it with http.ErrServerClosed, a normal
// exit.
func listenerFailed(err error) bool {
	return err != nil && !errors.Is(err, http.ErrServerClosed)
}
