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
	"github.com/carlosframework/platform/internal/replicas"
)

const (
	replicaAttemptTimeout = 3 * time.Second
	// copy SR-3-C01 (provisional)
	replicaUnavailable = "no healthy copy is available. try again shortly"
	// copy SR-3-C02 (provisional)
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
	// Test seam for the interval between transport completion and timer stop.
	afterRoundTrip func(context.Context)
}

func replicaProxy(host, fleet string, p *replicaProber, hub *TunnelHub) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:   tunnelRewrite,
		Transport: &replicaTransport{host: host, fleet: fleet, p: p, hub: hub},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errReplicaUnavailable) {
				noteCause(r, apperr.CauseFleetDark)
				w.Header().Set("Retry-After", "2")
				http.Error(w, replicaUnavailable, http.StatusServiceUnavailable)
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
	live := t.p.Live(t.host)
	body := replicaBody(req.Body)
	owned := false
	defer func() {
		if !owned && body != nil {
			body.Close()
		}
	}()
	if len(live) == 0 {
		return nil, errReplicaUnavailable
	}
	start := (t.cursor.Add(1) - 1) % uint64(len(live))
	last := errReplicaUnavailable
	attempts := 0
	var dispatched, anyDispatched bool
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
		if i > 0 && dispatched && body != nil {
			if req.GetBody == nil {
				return nil, &replicaUnrepeatedError{last}
			}
			next, err := req.GetBody()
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
		if replicas.RetryAllowed(req.Method, true, started.Load()) && (body == nil || req.GetBody != nil) {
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
		var timerMu sync.Mutex
		var timer *time.Timer
		headersDone := false
		startTimer := func() {
			timerMu.Lock()
			defer timerMu.Unlock()
			if canTimeOut && !headersDone && timer == nil {
				timer = time.AfterFunc(replicaAttemptTimeout, func() {
					timerMu.Lock()
					defer timerMu.Unlock()
					if !headersDone {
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
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				// Upload time never consumes the header wait. The mutex also
				// prevents a late write callback arming after headers arrived.
				if info.Err == nil && hasBody {
					startTimer()
				}
			},
		})
		attempt := req.Clone(ctx)
		attempt.Body = body
		// Only this loop may reproduce a body. ClientConn itself has no retry
		// loop; never expose GetBody to a lower transport or an upgrade helper.
		attempt.GetBody = nil
		resp, didDispatch, err := t.hub.replicaRoundTrip(t.fleet+"/"+box, attempt)
		if t.afterRoundTrip != nil {
			t.afterRoundTrip(ctx)
		}
		dispatched = didDispatch
		anyDispatched = anyDispatched || dispatched
		owned = owned || dispatched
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
		if dispatched && body != nil {
			body.Close()
		}
		if !dispatched || t.hub.probeConnection(t.fleet+"/"+box) == nil {
			t.p.Eject(t.host, box)
		}
		if !replicas.RetryAllowed(req.Method, dispatched, responseStarted) {
			return nil, &replicaUnrepeatedError{last}
		}
	}
	if !anyDispatched && len(t.p.Live(t.host)) == 0 {
		return nil, errReplicaUnavailable
	}
	return nil, last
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
