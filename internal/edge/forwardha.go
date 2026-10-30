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
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// HAForwarder is the activator's half of region HA forwarding. The edge finds
// it with a type assertion on its Activator; an activator without it, or no
// activator, forwards nothing.
//
// ForwardTarget names the box a request for rt should go to, or "" to serve
// it here. NoteForward reports how the forward went, so the activator's
// holder cache can follow it. host is rt.Host, the route's own host, never an
// alias the request named.
type HAForwarder interface {
	ForwardTarget(ctx context.Context, rt registry.Route) string
	NoteForward(host string, res ForwardResult)
}

// ForwardOutcome is how one forward ended.
type ForwardOutcome int

const (
	// ForwardNotInView: the named box is not in this box's view, or no mesh
	// key is mirrored. Nothing was written; the request is served here.
	ForwardNotInView ForwardOutcome = iota
	// ForwardUnreachable: the named box could not be connected to within
	// forwardDialTimeout. This box answered 503, Retry-After: 10.
	ForwardUnreachable
	// ForwardDone: the request went to the named box and its answer, whatever
	// it was, was relayed, or this box refused the hop itself (Status 0).
	ForwardDone
)

// ForwardResult is what NoteForward is told. Status is the upstream's status,
// 0 when no answer came back from it (a hop this box refused, or a failure
// after connecting). Holder is the upstream's X-Carlos-Holder, "" when absent.
type ForwardResult struct {
	Outcome ForwardOutcome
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

// frontForwardHA is the front-door decision, called in ServeHTTP right after
// route lookup. It reports whether it answered. False, serve here, unless the
// request has a local route (the caller's ok), is not a verified hop, a door
// call or a tunnel delivery, its route is born HA, activator-managed and not
// reached through a regional name, and the activator names a box. Then the
// request is forwarded, the activator is told how it went, and it is answered
// unless the box was not in view.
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
	ref := fw.ForwardTarget(r.Context(), up.route)
	if ref == "" {
		return false
	}
	res := e.forwardHA(w, r, host, ref)
	fw.NoteForward(up.route.Host, res)
	return res.Outcome != ForwardNotInView
}

// forwardHA sends r to the box labelled ref over a signed hop for host. A box
// out of view, or no mesh key, writes nothing and answers ForwardNotInView.
// Otherwise the hop is admitted and signed as backhaulTo's is, over this
// edge's forward transport to ref. A failure to connect is answered 503,
// Retry-After: 10; every other answer is the holder's, relayed as is.
//
// It repeats the arrived-hop guard: a verified hop is never forwarded, so a
// forwarding loop needs this line and frontForwardHA's to be wrong at once.
func (e *Edge) forwardHA(w http.ResponseWriter, r *http.Request, host, ref string) ForwardResult {
	m := e.homes.Load()
	if m == nil || hopVerified(r.Context()) {
		return ForwardResult{Outcome: ForwardNotInView}
	}
	dial, ok := m.boxInView(ref, time.Now())
	if !ok {
		return ForwardResult{Outcome: ForwardNotInView}
	}
	key := signingKey(m.meshKeys())
	if len(key) == 0 {
		e.logThrottled("forward-no-mesh-key", fmt.Sprintf("%s is held on %s but no mesh key is mirrored; serving here", host, ref))
		return ForwardResult{Outcome: ForwardNotInView}
	}
	res := ForwardResult{Outcome: ForwardDone}
	onError := func(w http.ResponseWriter, r *http.Request, err error) {
		var connect *forwardConnectError
		if errors.As(err, &connect) && r.Context().Err() == nil {
			e.logThrottled("forward-unreachable "+ref, fmt.Sprintf("forward %s → %s (%s): %v; answering 503 + Retry-After: 10", host, ref, dial, err))
			res.Outcome = ForwardUnreachable
			w.Header().Set("Retry-After", "10")
			MarkAnswered(r)
			http.Error(w, "instance is waking elsewhere; retry shortly", http.StatusServiceUnavailable)
			return
		}
		// After connecting, or the client left: backhaul's bad gateway.
		e.logThrottled("forward-error "+ref, fmt.Sprintf("forward %s → %s (%s): %v", host, ref, dial, err))
		w.WriteHeader(http.StatusBadGateway)
	}
	onResponse := func(resp *http.Response) {
		res.Status = resp.StatusCode
		res.Holder = resp.Header.Get(holderHeader)
	}
	e.hopTo(w, r, host, dial, ref, key, "forward", e.forwardTransport(dial), onError, onResponse)
	return res
}

// forwardTransport is the cached transport to the holder at dial, as
// backhaulTransport is per EIP and for the same reasons, with one difference:
// connecting (TCP and TLS) has forwardDialTimeout in all, and a failure there
// is a forwardConnectError. A separate cache, so backhaulTo's 5 s transports
// to the same address are never this one.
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
	tr := &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			name, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, &forwardConnectError{err}
			}
			ctx, cancel := context.WithTimeout(ctx, forwardDialTimeout)
			defer cancel()
			raw, err := forwardDial(ctx, network, net.JoinHostPort(dial, backhaulPort))
			if err != nil {
				return nil, &forwardConnectError{err}
			}
			conn := tls.Client(raw, &tls.Config{ServerName: name, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12})
			if err := conn.HandshakeContext(ctx); err != nil {
				raw.Close()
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
