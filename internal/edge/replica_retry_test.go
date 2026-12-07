package edge

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReplicaPostIsNotReplayedAfterDispatch(t *testing.T) {
	for _, key := range []string{"", "key"} {
		t.Run("idempotency="+key, func(t *testing.T) {
			var n atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				n.Add(1)
				panic(http.ErrAbortHandler)
			}
			hub, p, rt := replicaProxyFixture(t, handler, handler)
			req, out := withOutcome(replicaDispatchRequest(t, "POST", strings.NewReader("increment")))
			req.Header.Set("Idempotency-Key", key)
			_, proxyErr := replicaProxy(rt.Host, "pi", p, hub).Transport.RoundTrip(req)
			increments, attempts := int(n.Load()), out.replicaAttempts
			// TestReplicaPostIsNotReplayedAfterDispatch
			if increments != 1 || attempts != 1 || proxyErr == nil {
				t.Fatal("ambiguous POST was repeated")
			}
			if len(p.Live(rt.Host)) != 2 {
				t.Fatal("ambiguous dispatched error ejected copy")
			}
		})
	}
	t.Run("missing channel preserves body", func(t *testing.T) {
		hub, _, _ := replicaProxyFixture(t)
		body := &replicaReadCounter{Reader: strings.NewReader("payload")}
		req := replicaDispatchRequest(t, "POST", body)
		_, reach, err := hub.replicaRoundTrip("pi/missing", req)
		if reach != reachNotWritten || err == nil || body.reads != 0 || body.closed {
			t.Fatal("missing channel consumed body")
		}
	})
}

type replicaReadCounter struct {
	io.Reader
	reads  int
	closed bool
}

func (r *replicaReadCounter) Read(b []byte) (int, error) { r.reads++; return r.Reader.Read(b) }
func (r *replicaReadCounter) Close() error               { r.closed = true; return nil }

func TestReplicaGetRetryBeforeHeaders(t *testing.T) {
	for _, method := range []string{"GET", "HEAD"} {
		t.Run(method, func(t *testing.T) {
			var calls atomic.Int32
			hub, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); panic(http.ErrAbortHandler) }, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(204) })
			req, out := withOutcome(replicaDispatchRequest(t, method, nil))
			resp, err := replicaProxy(rt.Host, "pi", p, hub).Transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if calls.Load() != 2 || out.replicaAttempts != 2 || out.replicaBox != "box-01" {
				t.Fatalf("retry metadata: %+v, %d", out, calls.Load())
			}
		})
	}
	t.Run("one pass", func(t *testing.T) {
		var calls atomic.Int32
		f := func(w http.ResponseWriter, r *http.Request) { calls.Add(1); panic(http.ErrAbortHandler) }
		h, p, rt := replicaProxyFixture(t, f, f)
		_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "GET", nil))
		if err == nil || calls.Load() != 2 {
			t.Fatalf("unbounded retry: %d %v", calls.Load(), err)
		}
	})
	t.Run("one shot body", func(t *testing.T) {
		var calls atomic.Int32
		f := func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		}
		h, p, rt := replicaProxyFixture(t, f, f)
		req := replicaDispatchRequest(t, "GET", io.NopCloser(strings.NewReader("once")))
		_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(req)
		if err == nil || calls.Load() != 1 {
			t.Fatal("one shot body replayed")
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		var calls atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f := func(w http.ResponseWriter, r *http.Request) { calls.Add(1); cancel(); <-r.Context().Done() }
		h, p, rt := replicaProxyFixture(t, f, f)
		req := replicaDispatchRequest(t, "GET", nil).WithContext(ctx)
		_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(req)
		if err == nil || calls.Load() != 1 {
			t.Fatal("canceled request retried")
		}
	})
	// #1777: a copy that is slow but whose tunnel answers a ping keeps the
	// request. Re-sending it would run it twice, since the app never stops.
	// The copy answers only once its real ping has succeeded, so the ping's
	// answer, not a longer fixed wait, is what keeps it.
	t.Run("slow live copy is not re-sent", func(t *testing.T) {
		pinged := make(chan struct{})
		var slowCalls atomic.Int32
		h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
			slowCalls.Add(1)
			select {
			case <-pinged:
				w.WriteHeader(204)
			case <-r.Context().Done():
			}
		}, func(http.ResponseWriter, *http.Request) { t.Error("slow live copy was re-sent") })
		proxy := replicaProxy(rt.Host, "pi", p, h)
		transport := proxy.Transport.(*replicaTransport)
		var pingErr error
		transport.alive = func(ctx context.Context, channel string) (uint64, error) {
			gen, err := h.pingReplica(ctx, channel)
			if pingErr = err; err == nil {
				close(pinged)
			}
			return gen, err
		}
		req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("slow copy: %v (ping: %v)", err, pingErr)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 || slowCalls.Load() != 1 || out.replicaAttempts != 1 {
			t.Fatalf("slow copy: status=%d calls=%d attempts=%d", resp.StatusCode, slowCalls.Load(), out.replicaAttempts)
		}
	})
	// A box that stops answering on a tunnel that never closed is re-sent
	// once its real ping has failed, on either end of the tunnel. A stall in
	// the hub's own writes leaves the failed PING holding the connection's
	// write lock; the re-send must not wait on it.
	for _, hubSide := range []bool{false, true} {
		name := "box stops writing"
		if hubSide {
			name = "hub writes stall"
		}
		t.Run("black-holed copy is re-sent: "+name, func(t *testing.T) {
			hole := &replicaBlackHole{closed: make(chan struct{})}
			h, p, rt := replicaProxyFixtureWrap(t, func(i int, side bool, c net.Conn) net.Conn {
				if i != 0 || side != hubSide {
					return c
				}
				hole.Conn = c
				return hole
			}, func(w http.ResponseWriter, r *http.Request) {
				hole.on.Store(true)
				<-r.Context().Done()
			}, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
			t.Cleanup(func() { hole.Close() })
			proxy := replicaProxy(rt.Host, "pi", p, h)
			transport := proxy.Transport.(*replicaTransport)
			var pingErr error
			transport.alive = func(ctx context.Context, channel string) (uint64, error) {
				gen, err := h.pingReplica(ctx, channel)
				pingErr = err
				return gen, err
			}
			req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
			hi := replicaAttemptTimeout + replicaLivenessTimeout + 2*time.Second
			start := time.Now()
			type result struct {
				resp *http.Response
				err  error
			}
			done := make(chan result, 1)
			go func() {
				resp, err := transport.RoundTrip(req)
				done <- result{resp, err}
			}()
			var res result
			select {
			case res = <-done:
			case <-time.After(hi):
				// A re-send stuck behind the stalled connection: unstick it
				// so the test fails instead of hanging.
				hole.Close()
				res = <-done
				t.Fatalf("re-send waited on the stalled copy past %s", hi)
			}
			if res.err != nil {
				t.Fatal(res.err)
			}
			resp := res.resp
			resp.Body.Close()
			if d := time.Since(start); pingErr == nil || d > hi || out.replicaAttempts != 2 || out.replicaBox != "box-01" {
				t.Fatalf("black-holed copy: ping=%v attempts=%d box=%s after %s (max %s)", pingErr, out.replicaAttempts, out.replicaBox, d, hi)
			}
			if live := p.Live(rt.Host); len(live) != 1 || live[0].Box != "box-01" {
				t.Fatalf("copy that failed its ping still live: %+v", live)
			}
		})
	}
}

func TestReplicaPreDispatchPostRetry(t *testing.T) {
	var calls atomic.Int32
	h, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("missing channel reached") }, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "once" {
			t.Errorf("body %q %v", b, err)
		}
		w.WriteHeader(204)
	})
	// Model a captured Live set followed by loss of A before channel lookup.
	dispatch := NewTunnelHub("tunnel.example.com", nil)
	dispatch.conns["pi/box-01"] = h.channel("pi/box-01")
	body := &replicaReadCounter{Reader: strings.NewReader("once")}
	req, out := withOutcome(replicaDispatchRequest(t, "POST", body))
	resp, err := replicaProxy(rt.Host, "pi", p, dispatch).Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if calls.Load() != 1 || out.replicaAttempts != 2 || out.replicaBox != "box-01" || len(p.Live(rt.Host)) != 1 {
		t.Fatal("missing channel did not retry POST and eject")
	}
}

func TestReplicaResponseStartedRefusesRetry(t *testing.T) {
	var calls atomic.Int32
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusEarlyHints)
		panic(http.ErrAbortHandler)
	}, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "GET", nil))
	if err == nil || calls.Load() != 1 {
		t.Fatal("response-started request repeated")
	}
}

func TestReplicaGetRetryReproducibleBody(t *testing.T) {
	var calls atomic.Int32
	f := func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "twice" {
			t.Errorf("reproduced body: %q %v", b, err)
		}
		if calls.Add(1) == 1 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(204)
	}
	h, p, rt := replicaProxyFixture(t, f, f)
	resp, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "GET", strings.NewReader("twice")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if calls.Load() != 2 {
		t.Fatal("reproducible body did not retry")
	}
}

func TestReplicaRetrySkipsNewlyUnhealthyCopy(t *testing.T) {
	var p *replicaProber
	h, prober, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		p.Eject("shop.example.com", "box-01")
		panic(http.ErrAbortHandler)
	}, func(http.ResponseWriter, *http.Request) { t.Error("ejected retry candidate was dispatched") })
	p = prober
	req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
	_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(req)
	if err == nil || out.replicaAttempts != 1 {
		t.Fatal("retried outside the live set")
	}
}

func TestReplicaNoHealthyCopiesAfterMissingChannels(t *testing.T) {
	_, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("dispatched") })
	h := NewTunnelHub("tunnel.example.com", nil)
	body := &replicaReadCounter{Reader: strings.NewReader("once")}
	_, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "POST", body))
	if err != errReplicaUnavailable || body.reads != 0 || !body.closed {
		t.Fatal("missing set was not closed and reported unavailable")
	}
}

// Q17: a slow healthy request must keep the legacy header-wait behavior
// when its expiry cannot safely lead to another attempt.
func TestReplicaSlowNonRetryableAndLastAttempt(t *testing.T) {
	for _, scenario := range []string{"POST", "GET last copy", "GET final attempt", "GET one-shot body"} {
		t.Run(scenario, func(t *testing.T) {
			var slowCalls, otherCalls atomic.Int32
			slow := func(w http.ResponseWriter, r *http.Request) {
				slowCalls.Add(1)
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-timer.C:
					w.WriteHeader(204)
				case <-r.Context().Done():
				}
			}
			other := func(w http.ResponseWriter, r *http.Request) { otherCalls.Add(1); panic(http.ErrAbortHandler) }
			handlers := []http.HandlerFunc{slow, other}
			method := "GET"
			var body io.Reader
			wantAttempts, wantOthers := 1, int32(0)
			switch scenario {
			case "POST":
				method = "POST"
				body = strings.NewReader("upload")
			case "GET last copy":
				handlers = []http.HandlerFunc{slow}
			case "GET final attempt":
				handlers = []http.HandlerFunc{other, slow}
				wantAttempts, wantOthers = 2, 1
			case "GET one-shot body":
				body = io.NopCloser(strings.NewReader("once"))
			}
			h, p, rt := replicaProxyFixture(t, handlers...)
			req, out := withOutcome(replicaDispatchRequest(t, method, body))
			if scenario == "GET one-shot body" {
				// Match an inbound request with an unknown-length upload.
				// ReverseProxy treats an inbound ContentLength of 0 as empty.
				req.ContentLength = -1
			}
			w := httptest.NewRecorder()
			replicaProxy(rt.Host, "pi", p, h).ServeHTTP(w, req)
			if w.Code != 204 || slowCalls.Load() != 1 || otherCalls.Load() != wantOthers || out.replicaAttempts != wantAttempts {
				t.Fatalf("slow request: status=%d slow=%d other=%d attempts=%d", w.Code, slowCalls.Load(), otherCalls.Load(), out.replicaAttempts)
			}
		})
	}
}

func TestReplicaReplayableUploadExcludedFromHeaderWait(t *testing.T) {
	var calls atomic.Int32
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if string(b) != "upload" {
			t.Errorf("body = %q", b)
		}
		w.WriteHeader(204)
	}, func(http.ResponseWriter, *http.Request) { t.Error("upload time caused a retry") })
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	req, out := withOutcome(replicaDispatchRequest(t, "GET", reader))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("upload")), nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			io.WriteString(writer, "upload")
		case <-req.Context().Done():
		}
		writer.Close()
	}()
	resp, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	reader.Close()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("upload fixture did not stop")
	}
	if err != nil || resp.StatusCode != 204 || calls.Load() != 1 || out.replicaAttempts != 1 {
		t.Fatalf("upload: response=%v err=%v calls=%d attempts=%d", resp, err, calls.Load(), out.replicaAttempts)
	}
}

func TestReplicaDispatchedThenMissingIsNotFleetDark(t *testing.T) {
	// A is a real dispatch that closes its channel; B disappears only in
	// the dispatch hub, after the health set was captured. Both end ejected.
	var dispatch *TunnelHub
	h, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) { dispatch.CloseChannel("pi/box-00") }, func(http.ResponseWriter, *http.Request) { t.Error("missing B dispatched") })
	dispatch = NewTunnelHub("tunnel.example.com", nil)
	dispatch.conns["pi/box-00"] = h.channel("pi/box-00")
	req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
	w := httptest.NewRecorder()
	replicaProxy(rt.Host, "pi", p, dispatch).ServeHTTP(w, req)
	if w.Code != 502 || w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), replicaUnavailable) || out.replicaAttempts != 2 || len(p.Live(rt.Host)) != 0 {
		t.Fatalf("dispatched request misclassified: status=%d body=%q attempts=%d live=%d", w.Code, w.Body.String(), out.replicaAttempts, len(p.Live(rt.Host)))
	}
}

// Keep response-start refusal under Q17: after 103 the same slow request
// cannot be retried, so its failover timer must no longer cancel it.
func TestReplicaInformationalResponseStopsHeaderTimer(t *testing.T) {
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			w.WriteHeader(204)
		case <-r.Context().Done():
		}
	}, func(http.ResponseWriter, *http.Request) { t.Error("response-started request repeated") })
	resp, err := replicaProxy(rt.Host, "pi", p, h).Transport.RoundTrip(replicaDispatchRequest(t, "GET", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
}

// Response headers end the timer's authority: a liveness check that would
// fail must not cancel a stream whose headers already arrived, or the body
// is cut off after the proxy has sent the status.
func TestReplicaHeadersWinTimerRace(t *testing.T) {
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-time.After(replicaAttemptTimeout + 1500*time.Millisecond):
			io.WriteString(w, "complete")
		case <-r.Context().Done():
		}
	}, func(http.ResponseWriter, *http.Request) { t.Error("successful response retried") })
	proxy := replicaProxy(rt.Host, "pi", p, h)
	transport := proxy.Transport.(*replicaTransport)
	var checks atomic.Int32
	transport.alive = func(context.Context, string) (uint64, error) { checks.Add(1); return 0, errors.New("copy gone") }
	// Headers have returned; hold the proxy here past the point the timer
	// would fire, before RoundTrip's own stop.
	transport.afterRoundTrip = func(ctx context.Context) {
		select {
		case <-ctx.Done():
		case <-time.After(replicaAttemptTimeout + 500*time.Millisecond):
		}
	}
	req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "complete" || out.replicaAttempts != 1 || checks.Load() != 0 {
		t.Fatalf("headers did not win: status=%d body=%q attempts=%d checks=%d", w.Code, w.Body.String(), out.replicaAttempts, checks.Load())
	}
}

// Headers that arrive while the liveness ping is still out also end the
// timer's authority: the ping failing afterwards must not cancel the stream.
// The check starts, the copy then sends headers, and the check fails only
// once RoundTrip has returned them.
func TestReplicaHeadersDuringFailedPing(t *testing.T) {
	probing, headersSeen := make(chan struct{}), make(chan struct{})
	h, p, rt := replicaProxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-probing:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		// A wrong cancel lands microseconds after the failed check; the
		// body follows well after that.
		select {
		case <-time.After(time.Second):
			io.WriteString(w, "complete")
		case <-r.Context().Done():
		}
	}, func(http.ResponseWriter, *http.Request) { t.Error("successful response retried") })
	proxy := replicaProxy(rt.Host, "pi", p, h)
	transport := proxy.Transport.(*replicaTransport)
	var checks atomic.Int32
	transport.alive = func(context.Context, string) (uint64, error) {
		checks.Add(1)
		close(probing)
		<-headersSeen
		return 0, errors.New("copy gone")
	}
	var once sync.Once
	transport.afterRoundTrip = func(context.Context) { once.Do(func() { close(headersSeen) }) }
	req, out := withOutcome(replicaDispatchRequest(t, "GET", nil))
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "complete" || out.replicaAttempts != 1 || checks.Load() != 1 {
		t.Fatalf("headers during ping: status=%d body=%q attempts=%d checks=%d", w.Code, w.Body.String(), out.replicaAttempts, checks.Load())
	}
}

// replicaBlackHole models a box that stops writing on a tunnel that stays
// open: once on, every write blocks until the conn is closed, so pings
// go unanswered.
type replicaBlackHole struct {
	net.Conn
	on     atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (c *replicaBlackHole) Write(b []byte) (int, error) {
	if c.on.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

func (c *replicaBlackHole) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// One liveness ping per connection however many waves of slow requests
// ask (#1777): a caller that gives up does not free the slot while the
// ping is still unanswered, and each caller still meets its own deadline.
func TestReplicaLivenessPingSharedAcrossWaves(t *testing.T) {
	hole := &replicaBlackHole{closed: make(chan struct{})}
	h, _, _ := replicaProxyFixtureWrap(t, func(i int, hubSide bool, c net.Conn) net.Conn {
		if hubSide {
			return c
		}
		hole.Conn = c
		return hole
	}, func(http.ResponseWriter, *http.Request) {})
	t.Cleanup(func() { hole.Close() })
	const channel = "pi/box-00"
	// Answered: the slot is free again afterwards.
	if _, err := h.pingReplica(context.Background(), channel); err != nil {
		t.Fatal(err)
	}
	tc := h.channel(channel)
	slot := func() *sharedPing {
		tc.livePingMu.Lock()
		defer tc.livePingMu.Unlock()
		return tc.livePing
	}
	if slot() != nil {
		t.Fatal("answered ping kept the slot")
	}
	hole.on.Store(true)
	wave := func(n int) {
		t.Helper()
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				defer cancel()
				start := time.Now()
				gen, err := h.pingReplica(ctx, channel)
				if !errors.Is(err, context.DeadlineExceeded) || gen != tc.generation || time.Since(start) > time.Second {
					t.Errorf("unanswered ping: gen=%d err=%v after %s", gen, err, time.Since(start))
				}
			}()
		}
		wg.Wait()
	}
	wave(3)
	first := slot()
	if first == nil {
		t.Fatal("unanswered ping freed its slot when its callers gave up")
	}
	wave(3)
	if slot() != first {
		t.Fatal("a second wave started another ping")
	}
	// The connection closing ends the ping and frees the slot.
	hole.Close()
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("ping outlived its connection")
	}
	if slot() != nil {
		t.Fatal("ended ping kept the slot")
	}
}

// A failed ping is held against the connection it reached: a copy that has
// reconnected since keeps its place.
func TestReplicaEjectConnMatchesGeneration(t *testing.T) {
	h, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(http.ResponseWriter, *http.Request) {})
	gen := h.channel("pi/box-00").generation
	for _, stale := range []uint64{0, gen + 100} {
		p.EjectConn(rt.Host, "box-00", stale)
		if len(p.Live(rt.Host)) != 2 {
			t.Fatalf("failure on connection %d ejected the copy on %d", stale, gen)
		}
	}
	p.EjectConn(rt.Host, "box-00", gen)
	if live := p.Live(rt.Host); len(live) != 1 || live[0].Box != "box-01" {
		t.Fatalf("failure on the current connection kept the copy: %+v", live)
	}
}
