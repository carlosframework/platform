package edge

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// witnessStats is what one restart run measured. p50, p99 and max are the
// ADDED wait: each request's latency minus the baseline p50 (the latency of
// requests that finished before the restart began).
type witnessStats struct {
	requests, ok, s502, s503, other int
	p50, p99, max                   time.Duration
	// gap is how long the upstream refused, from the start of its Shutdown
	// until the new server was listening.
	gap time.Duration
	// held counts requests whose added wait exceeded witnessHeldOver.
	held int
	// resets and refused split s502 by the cause the edge filed for it
	// (apperr.CauseReset, apperr.CauseRefused). A reset is the boundary case
	// the dial hold cannot cover: the kernel had already accepted the
	// connection into the old upstream's backlog when its Shutdown closed the
	// listener, so the dial succeeded and the connection was then reset.
	resets, refused int
}

const (
	witnessHost    = "shop.example.com"
	witnessWorkers = 8
	// witnessPace is each worker's pause between requests. It keeps the load
	// steady rather than a spin; it is not a synchronization sleep.
	witnessPace     = 5 * time.Millisecond
	witnessBaseline = time.Second
	witnessGap      = 1500 * time.Millisecond
	witnessAfter    = time.Second
	// witnessHeldOver is the added wait past which a request counts as held.
	witnessHeldOver = 100 * time.Millisecond
	// witnessMaxResets bounds the boundary resets a positive run may see: at
	// most one in-flight request per worker can sit in the old upstream's
	// backlog when its listener closes.
	witnessMaxResets = witnessWorkers
)

type witnessSample struct {
	start, end time.Time
	status     int // 0 = transport error
}

// witnessUpstream answers / and /healthz with 200.
func witnessUpstream() *http.Server {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }
	mux.HandleFunc("/", ok)
	mux.HandleFunc("/healthz", ok)
	return &http.Server{Handler: mux}
}

// runRestartWitness drives eight keep-alive workers through e (served by an
// httptest server on 127.0.0.1) at the host witnessHost. listen binds the
// upstream's fixed address and is called once per server: first to start it,
// then again after the gap to bring the restarted one up. The runner does
// baseline load, Shutdown with a 5 s drain, a gap in which the address
// refuses, the restart, and load for another second.
func runRestartWitness(t *testing.T, e *Edge, listen func() (net.Listener, error)) witnessStats {
	t.Helper()

	// Proxy failures are filed through the edge's own error sink, which is
	// how the witness tells a boundary reset from a refused dial.
	sink := &memErrSink{}
	e.EnableErrors(sink)
	srv := httptest.NewServer(e)
	defer srv.Close()

	up1 := witnessUpstream()
	l1, err := listen()
	if err != nil {
		t.Fatalf("listen (first): %v", err)
	}
	go up1.Serve(l1)

	client := &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: witnessWorkers},
	}
	defer client.CloseIdleConnections()

	stop := make(chan struct{})
	var (
		mu      sync.Mutex
		samples []witnessSample
		wg      sync.WaitGroup
	)
	for i := 0; i < witnessWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var mine []witnessSample
			defer func() {
				mu.Lock()
				samples = append(samples, mine...)
				mu.Unlock()
			}()
			for {
				select {
				case <-stop:
					return
				default:
				}
				req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
				req.Host = witnessHost
				s := witnessSample{start: time.Now()}
				resp, err := client.Do(req)
				if err == nil {
					_, err = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					if err == nil {
						s.status = resp.StatusCode
					}
				}
				s.end = time.Now()
				mine = append(mine, s)
				select {
				case <-stop:
					return
				case <-time.After(witnessPace):
				}
			}
		}()
	}

	time.Sleep(witnessBaseline)

	// The restart, as the instance drain does it.
	shutStart := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := up1.Shutdown(ctx); err != nil {
		t.Errorf("upstream Shutdown: %v", err)
	}
	cancel()
	time.Sleep(witnessGap)

	up2 := witnessUpstream()
	l2, err := listen()
	if err != nil {
		close(stop)
		wg.Wait()
		t.Fatalf("listen (restart): %v", err)
	}
	restarted := time.Now()
	go up2.Serve(l2)
	defer up2.Close()

	time.Sleep(witnessAfter)
	close(stop)
	wg.Wait()

	// Baseline: requests that finished before the restart began.
	var base []time.Duration
	for _, s := range samples {
		if s.end.Before(shutStart) && s.status == http.StatusOK {
			base = append(base, s.end.Sub(s.start))
		}
	}
	if len(base) == 0 {
		t.Fatalf("no baseline requests completed in %v", witnessBaseline)
	}
	sortDurations(base)
	baseP50 := percentile(base, 0.50)

	st := witnessStats{gap: restarted.Sub(shutStart)}
	for _, rec := range sink.snap() {
		if rec.Status != http.StatusBadGateway {
			continue
		}
		switch rec.Cause {
		case apperr.CauseReset:
			st.resets++
		case apperr.CauseRefused:
			st.refused++
		}
	}
	var added []time.Duration
	for _, s := range samples {
		st.requests++
		switch s.status {
		case http.StatusOK:
			st.ok++
		case http.StatusBadGateway:
			st.s502++
		case http.StatusServiceUnavailable:
			st.s503++
		default:
			st.other++
		}
		w := s.end.Sub(s.start) - baseP50
		if w < 0 {
			w = 0
		}
		if w > witnessHeldOver {
			st.held++
		}
		added = append(added, w)
	}
	sortDurations(added)
	st.p50 = percentile(added, 0.50)
	st.p99 = percentile(added, 0.99)
	st.max = added[len(added)-1]
	return st
}

func sortDurations(d []time.Duration) {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
}

// percentile reads the q quantile from an ascending slice.
func percentile(d []time.Duration, q float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	return d[int(float64(len(d)-1)*q)]
}

func logWitness(t *testing.T, route string, st witnessStats) {
	t.Helper()
	t.Logf("local-hold witness: route=%s gap=%v requests=%d ok=%d 502=%d 503=%d other=%d added_wait p50=%v p99=%v max=%v held=%d resets=%d",
		route, st.gap.Round(time.Millisecond), st.requests, st.ok, st.s502, st.s503, st.other, st.p50, st.p99, st.max, st.held, st.resets)
}

// checkWitness is the pass rule for a held route: no failures, a max added
// wait under gap+extra, and at least gap/2 of it, so a run in which nothing
// was actually held (the restart missed the load) cannot pass.
//
// One failure is tolerated, and only in a bounded number: a 502 the edge
// filed as a reset. It is a request whose connection the old upstream's
// kernel backlog had accepted when Shutdown closed the listener, so the dial
// held nothing back and the connection was reset. At most one per worker can
// be in that state. Every other 502 (refused, timeout, proxy) still fails.
func checkWitness(t *testing.T, st witnessStats, extra time.Duration) {
	t.Helper()
	if st.s503 != 0 || st.other != 0 || st.s502-st.resets != 0 {
		t.Errorf("failures during restart: 502=%d (of which resets=%d) 503=%d other=%d, want none but boundary resets", st.s502, st.resets, st.s503, st.other)
	}
	if st.resets > witnessMaxResets {
		t.Errorf("boundary resets = %d, want at most %d (one per worker)", st.resets, witnessMaxResets)
	}
	if st.max >= st.gap+extra {
		t.Errorf("max added wait %v, want under gap+%v = %v", st.max, extra, st.gap+extra)
	}
	if st.max < st.gap/2 {
		t.Errorf("max added wait %v, want at least gap/2 = %v: no request was held through the restart", st.max, st.gap/2)
	}
}

// witnessEdge builds the witness's Edge with the rate limiter off on that
// Edge alone, so the eight workers measure the hold and nothing else.
func witnessEdge(t *testing.T, reg *registry.Registry, hold localHold) *Edge {
	t.Helper()
	e, err := newEdge(reg, nil, hold)
	if err != nil {
		t.Fatalf("newEdge: %v", err)
	}
	e.rateMode = RateOff
	t.Cleanup(e.probers.Stop)
	return e
}

// reserveLoopbackAddr picks a free 127.0.0.1 port and releases it, so the
// route can name an address the upstream binds later.
func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// listenTCPFixed binds addr, retrying briefly in case the kernel has not yet
// released it.
func listenTCPFixed(addr string) func() (net.Listener, error) {
	return func() (net.Listener, error) {
		var lastErr error
		for i := 0; i < 50; i++ {
			l, err := net.Listen("tcp", addr)
			if err == nil {
				return l, nil
			}
			lastErr = err
			time.Sleep(20 * time.Millisecond)
		}
		return nil, lastErr
	}
}

func witnessTCPEdge(t *testing.T, hold localHold) (*Edge, func() (net.Listener, error)) {
	t.Helper()
	addr := reserveLoopbackAddr(t)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: witnessHost, Kind: "service", Addr: addr, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return witnessEdge(t, reg, hold), listenTCPFixed(addr)
}

// TestLocalUpstreamRestartWitness restarts a local upstream under load and
// counts what the edge did with the requests that arrived while it refused.
// Its log lines are the evidence quoted for the roll blip.
func TestLocalUpstreamRestartWitness(t *testing.T) {
	if testing.Short() {
		t.Skip("restart witness takes about 5 s")
	}

	t.Run("tcp", func(t *testing.T) {
		t.Parallel()
		e, listen := witnessTCPEdge(t, defaultLocalHold())
		st := runRestartWitness(t, e, listen)
		logWitness(t, "tcp", st)
		checkWitness(t, st, time.Second)
	})

	t.Run("unix", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix sockets")
		}
		sock := filepath.Join(shortSockDir(t), "app.sock")
		reg := openReg(t)
		if err := reg.Upsert(registry.Route{Host: witnessHost, Kind: "instance", Socket: sock, Status: "ready"}); err != nil {
			t.Fatalf("upsert: %v", err)
		}
		e := witnessEdge(t, reg, defaultLocalHold())
		st := runRestartWitness(t, e, func() (net.Listener, error) { return net.Listen("unix", sock) })
		logWitness(t, "unix", st)
		checkWitness(t, st, time.Second)
	})

	// A probed route: the probe ejects the upstream when it goes, the
	// requests wait for its readmission, and readmission takes up to R.
	t.Run("probed", func(t *testing.T) {
		t.Parallel()
		addr := reserveLoopbackAddr(t)
		h := provision.Health{Path: "/healthz", IntervalMS: 100, FailAfter: 1, RiseAfter: 2}
		reg := openReg(t)
		if err := reg.Upsert(registry.Route{Host: witnessHost, Kind: "service", Addrs: addr, Health: healthJSON(t, h), Status: "ready"}); err != nil {
			t.Fatalf("upsert: %v", err)
		}
		hold := defaultLocalHold()
		e := witnessEdge(t, reg, hold)
		r := readmitBound(1, 100*time.Millisecond, 2, hold.probe)
		if got, ok := e.probers.Hold(witnessHost); !ok || got != min(hold.dial+r, hold.cap) {
			t.Fatalf("Hold = (%v, %v), want (%v, true)", got, ok, min(hold.dial+r, hold.cap))
		}
		st := runRestartWitness(t, e, listenTCPFixed(addr))
		logWitness(t, "probed", st)
		checkWitness(t, st, r)
	})

	// Negative control: with the dial hold off the same restart must 502,
	// or the witness above could not have failed.
	t.Run("tcp-hold-off", func(t *testing.T) {
		t.Parallel()
		e, listen := witnessTCPEdge(t, noHold())
		st := runRestartWitness(t, e, listen)
		logWitness(t, "tcp-hold-off", st)
		if st.s502 == 0 {
			t.Errorf("502 count = 0 with the hold off, want > 0 (the witness cannot fail)")
		}
		if st.refused*2 <= st.s502 {
			t.Errorf("refused 502s = %d of %d, want most of them: the control must fail on the refused dial the hold removes", st.refused, st.s502)
		}
	})
}
