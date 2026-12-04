package edge

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// ackMap is a home map read in full from files keyed by their box.
func ackMap(t *testing.T, files ...map[string]any) *homeMap {
	t.Helper()
	m := newHomeMap(nil, "self")
	snap := &homeSnapshot{files: map[string]edgesFileView{}, read: true, departureComplete: true}
	for _, f := range files {
		key := edgesPrefix + f["box"].(string) + ".json"
		if k, ok := f["key"].(string); ok {
			key = k
			delete(f, "key")
		}
		parsed, err := parseEdgesFile(key, wakeBody(t, f))
		if err != nil {
			t.Fatal(err)
		}
		snap.files[key] = parsed
	}
	snap.hosts, _ = foldHomes(snap.files, m.self, false)
	m.snap = snap
	return m
}

// The fold adds every other box with an edges file, whatever its region,
// kind or the file's age, named by its key. It is never proof of a
// complete population (held floor capability ruling, 2026-11-10): that is
// the verb's list, so its flags are not read here.
func TestDrainAckPeersAreEveryFiledBox(t *testing.T) {
	now := time.Now().UTC()
	fresh, stale := now.Format(time.RFC3339), now.Add(-6*time.Hour).Format(time.RFC3339)
	m := ackMap(t,
		map[string]any{"v": 1, "box": "self", "generation": fresh, "region": "ie"},
		map[string]any{"v": 1, "box": "b", "generation": fresh, "region": "ie"},
		map[string]any{"v": 1, "box": "g-0123456789abcdef0123", "generation": fresh, "region": "ie"},
		map[string]any{"v": 1, "box": "far", "generation": fresh, "region": "us-east-1"},
		map[string]any{"v": 1, "box": "dead", "generation": stale, "region": "ie", "ha_handover": 1},
		map[string]any{"v": 1, "box": "nogen", "region": "ie"},
	)
	m.snap.departureComplete = false // not read: the fold only adds
	e := &Edge{}
	e.homes.Store(m)
	if got, want := e.DrainAckPeers(), []string{"b", "dead", "far", "g-0123456789abcdef0123", "nogen"}; !slices.Equal(got, want) {
		t.Fatalf("peers %v, want %v", got, want)
	}
	// A file whose box is not its key's is no file at all (hunt H3-M4): it
	// is refused like a body that will not parse, so it names no peer, and
	// the refresh that met it is a partial poll (departureComplete false).
	if _, err := parseEdgesFile(edgesPrefix+"misfiled.json", wakeBody(t, map[string]any{"v": 1, "box": "other", "generation": fresh})); err == nil {
		t.Fatal("a misfiled body parsed")
	}
	if p := (&Edge{}).DrainAckPeers(); p != nil {
		t.Fatalf("peers without a fold: %v", p)
	}
}

// drainServer is an edge-shaped server whose handler goes through the
// connection drain as ServeHTTP does: refused after the barrier, counted
// otherwise.
func drainServer(t *testing.T, d *connDrain, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, ok := d.track(w, r)
		if !ok {
			handoverExit(w, r, answerHolderUnreachable)
			return
		}
		defer done()
		h(w, r)
	}))
	d.serve(srv.Config)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func drainGet(t *testing.T, srv *httptest.Server, path string) *http.Response {
	t.Helper()
	resp, err := srv.Client().Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// The barrier: Connection: close from the drain on, nothing new admitted
// after it (today's 503, never reaching a handler) until
// EndConnectionDrain; with nothing in flight it returns at once.
func TestDrainConnectionsBarrier(t *testing.T) {
	e := &Edge{}
	var served atomic.Int32
	srv := drainServer(t, &e.conns, func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		io.WriteString(w, "ok")
	})
	resp := drainGet(t, srv, "/")
	resp.Body.Close()
	if resp.Close || resp.StatusCode != 200 {
		t.Fatal("Connection: close or a refusal before the drain")
	}
	if n, err := e.DrainConnections(context.Background(), time.Minute); n != 0 || err != nil {
		t.Fatalf("drain with nothing in flight: %d %v", n, err)
	}
	resp = drainGet(t, srv, "/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" || !resp.Close || served.Load() != 1 {
		t.Fatalf("after the barrier: %d %v, served %d", resp.StatusCode, resp.Header, served.Load())
	}
	e.EndConnectionDrain()
	resp = drainGet(t, srv, "/")
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Close || served.Load() != 2 {
		t.Fatalf("after EndConnectionDrain: %d", resp.StatusCode)
	}
}

// A request that finishes within the bound is waited for, not ended, and
// a request arriving while the drain waits (crossing the barrier) is
// refused, not counted.
func TestDrainConnectionsWaitsAndRefusesLateRequests(t *testing.T) {
	e := &Edge{}
	release := make(chan struct{})
	var late atomic.Int32
	srv := drainServer(t, &e.conns, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/late" {
			late.Add(1)
			return
		}
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-release
	})
	long := drainGet(t, srv, "/long")
	defer long.Body.Close()
	waitInFlight(t, e, 1)
	done := make(chan error, 1)
	go func() {
		n, err := e.DrainConnections(context.Background(), 5*time.Second)
		if n != 0 && err == nil {
			err = errors.New("a finished request was counted as closed")
		}
		done <- err
	}()
	waitFor(t, time.Second, "the barrier", func() bool {
		e.conns.mu.Lock()
		defer e.conns.mu.Unlock()
		return e.conns.barrier
	})
	resp := drainGet(t, srv, "/late")
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || late.Load() != 0 || e.InFlight() != 1 {
		t.Fatalf("a late request: %d, handler ran %d, in flight %d", resp.StatusCode, late.Load(), e.InFlight())
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.InFlight() != 0 {
		t.Fatal("the drain returned with a request in flight")
	}
}

// At the bound: a handler that ignores its context but is blocked on its
// connection (reading a body that never comes) ends when the connection
// is closed, is counted, and is joined before the drain returns.
func TestDrainConnectionsClosesTheConnectionAtTheBound(t *testing.T) {
	e := &Edge{}
	entered := make(chan struct{})
	srv := drainServer(t, &e.conns, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		_, _ = io.ReadAll(r.Body) // ignores the context: only the connection's close ends it
	})
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() {
		req, _ := http.NewRequest("POST", srv.URL+"/upload", pr)
		req.ContentLength = -1
		if resp, err := srv.Client().Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	_, _ = pw.Write([]byte("partial"))
	<-entered
	n, err := e.DrainConnections(context.Background(), 100*time.Millisecond)
	if n != 1 || err != nil {
		t.Fatalf("closed %d, %v; want 1 and joined", n, err)
	}
	if e.InFlight() != 0 {
		t.Fatal("returned before the handler left")
	}
}

// A handler that ignores both its context and its connection cannot be
// joined: the drain fails, it never reports zero.
func TestDrainConnectionsFailsWhenZeroIsNotReached(t *testing.T) {
	prev := drainJoinBound
	drainJoinBound = 100 * time.Millisecond
	defer func() { drainJoinBound = prev }()
	e := &Edge{}
	stuck := make(chan struct{})
	defer close(stuck)
	srv := drainServer(t, &e.conns, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-stuck
	})
	resp := drainGet(t, srv, "/stuck")
	defer resp.Body.Close()
	waitInFlight(t, e, 1)
	n, err := e.DrainConnections(context.Background(), 50*time.Millisecond)
	if n != 1 || !errors.Is(err, ErrDrainNotIdle) {
		t.Fatalf("closed %d, %v; want ErrDrainNotIdle", n, err)
	}
}

// A taken host's edge-held streams close at the next event boundary: the
// browser has every whole event, never a part of the next.
func TestCloseHeldHostAtAnEventBoundary(t *testing.T) {
	sent := make(chan struct{})
	h := newHeldHarness(t, heldTestConfig(), func(n int, w http.ResponseWriter, r *http.Request) {
		sseHead(w)
		sseSend(w, "id: 1\ndata: whole\n\n")
		sseSend(w, "id: 2\ndata: par")
		close(sent)
		<-r.Context().Done()
	})
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	<-sent
	waitFor(t, time.Second, "held", func() bool { return len(h.e.held.hosts()) == 1 })
	time.Sleep(50 * time.Millisecond) // the partial event reaches the task
	h.e.CloseHeldHost(heldTestHost)
	body, err := readFor(resp.Body, time.Second)
	if err != io.EOF {
		t.Fatalf("stream did not end: %v", err)
	}
	if !strings.Contains(body, "id: 1\ndata: whole\n\n") || strings.Contains(body, "par") {
		t.Fatalf("body %q: want the whole event and nothing of the next", body)
	}
	if r := <-h.ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v", r)
	}
	(&Edge{}).CloseHeldHost(heldTestHost) // no held set: nothing to do
}

// The connection drain closes the held streams still open here first, so
// they do not hold the drain to its bound.
func TestDrainConnectionsClosesHeldStreams(t *testing.T) {
	h := newHeldHarness(t, heldTestConfig(), func(int, http.ResponseWriter, *http.Request) {})
	h.act.asleep.Store(true)
	rt := registry.Route{Host: heldTestHost}
	h.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done, ok := h.e.conns.track(w, r)
		if !ok {
			handoverExit(w, r, answerHolderUnreachable)
			return
		}
		defer done()
		h.e.serveHeld(w, r, rt, h.proxy)
	}))
	h.e.conns.serve(h.srv.Config)
	h.start(t)
	resp := h.get(t, "/live?carlos_hold=1", nil)
	waitFor(t, time.Second, "held", func() bool { return len(h.e.held.hosts()) == 1 })
	start := time.Now()
	n, err := h.e.DrainConnections(context.Background(), 10*time.Second)
	if n != 0 || err != nil || time.Since(start) > 5*time.Second {
		t.Fatalf("drain: %d %v after %s", n, err, time.Since(start))
	}
	if _, err := readFor(resp.Body, time.Second); err != io.EOF {
		t.Fatalf("held stream did not end: %v", err)
	}
	if r := <-h.ends; r != heldCloseUnmanaged {
		t.Fatalf("close reason %v", r)
	}
}

func waitInFlight(t *testing.T, e *Edge, n int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if e.InFlight() == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("in flight %d, want %d", e.InFlight(), n)
}

// Through the real ServeHTTP: a forwarded request in flight is counted, a
// response while draining says Connection: close... and after the
// barrier a new request is refused; the one still running at the bound
// is ended, counted and joined.
func TestDrainConnectionsThroughServeHTTP(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/long" {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		io.WriteString(w, "ok")
	}))
	defer backend.Close()
	defer close(release)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.example.com", Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(e)
	e.conns.serve(srv.Config)
	srv.Start()
	defer srv.Close()
	get := func(path string) (*http.Response, error) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Host = "app.example.com"
		return srv.Client().Do(req)
	}
	short, err := get("/short")
	if err != nil {
		t.Fatal(err)
	}
	short.Body.Close()
	if short.StatusCode != 200 || short.Close {
		t.Fatal("before the drain")
	}
	resp, err := get("/long")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	waitInFlight(t, e, 1)
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := e.DrainConnections(context.Background(), 300*time.Millisecond)
		done <- result{n, err}
	}()
	time.Sleep(50 * time.Millisecond)
	late, err := get("/short")
	if err != nil {
		t.Fatal(err)
	}
	late.Body.Close()
	if late.StatusCode != http.StatusServiceUnavailable || !late.Close {
		t.Fatalf("a request after the barrier: %d", late.StatusCode)
	}
	if r := <-done; r.n != 1 || r.err != nil {
		t.Fatalf("drain %+v, want 1 closed and joined", r)
	}
	if e.InFlight() != 0 {
		t.Fatal("the drain returned with a request in flight")
	}
	_, _ = io.ReadAll(resp.Body)
}

// The connection drain's tracking ends with Edge.ServeHTTP, but the
// request's context ends with the request (CI 26b51463, case 12): a
// handler wrapping the edge keeps the request live after ServeHTTP
// returns, and the upgrade reservation's backstop must not fire until
// then. Only the drain's bound cancels the tracked context early.
func TestDrainTrackLeavesTheContextToTheRequest(t *testing.T) {
	e := &Edge{}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest("GET", "/", nil).WithContext(parent)
	tr, untrack, ok := e.conns.track(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("refused before any drain")
	}
	if e.InFlight() != 1 {
		t.Fatalf("in flight %d, want 1", e.InFlight())
	}
	untrack()
	if e.InFlight() != 0 {
		t.Fatalf("in flight %d after untrack, want 0", e.InFlight())
	}
	if err := tr.Context().Err(); err != nil {
		t.Fatalf("untrack ended the request's context: %v", err)
	}
	cancel()
	if tr.Context().Err() == nil {
		t.Fatal("the tracked context outlived the request")
	}

	// The bound still cancels a tracked request's context.
	r = httptest.NewRequest("GET", "/", nil)
	tr, untrack, _ = e.conns.track(httptest.NewRecorder(), r)
	defer untrack()
	if n, _ := e.DrainConnections(context.Background(), 10*time.Millisecond); n != 1 {
		t.Fatalf("the bound ended %d requests, want 1", n)
	}
	if tr.Context().Err() == nil {
		t.Fatal("the drain's bound did not cancel the tracked context")
	}
}

// A hijack works through each writer this branch wraps around the
// client's: Edge.ServeHTTP's tracked request (no writer wrap; its
// context must stay live while the hijacked stream runs) and the bounded
// exit's exitWriter, which also passes http.ErrNotSupported through
// unchanged so the reverse proxy reads it as it does on the bare writer.
func TestHijackThroughTheBranchWrappers(t *testing.T) {
	cases := map[string]func(http.ResponseWriter, *http.Request, http.HandlerFunc){
		"tracked": func(w http.ResponseWriter, r *http.Request, h http.HandlerFunc) {
			d := &connDrain{}
			r, done, ok := d.track(w, r)
			if !ok {
				t.Error("refused")
				return
			}
			defer done()
			h(w, r)
		},
		"exitWriter": func(w http.ResponseWriter, r *http.Request, h http.HandlerFunc) {
			handoverExit(w, r, h)
		},
		"tracked then exitWriter": func(w http.ResponseWriter, r *http.Request, h http.HandlerFunc) {
			d := &connDrain{}
			r, done, _ := d.track(w, r)
			defer done()
			handoverExit(w, r, h)
		},
	}
	for name, wrap := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wrap(w, r, func(w http.ResponseWriter, r *http.Request) {
					conn, brw, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Errorf("hijack: %v", err)
						return
					}
					defer conn.Close()
					if r.Context().Err() != nil {
						t.Error("the request's context ended at the hijack")
					}
					brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: test\r\nConnection: Upgrade\r\n\r\nhijacked")
					brw.Flush()
				})
			}))
			defer srv.Close()
			c, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
			got, _ := io.ReadAll(c)
			if !strings.HasPrefix(string(got), "HTTP/1.1 101 ") || !strings.HasSuffix(string(got), "hijacked") || strings.Contains(string(got), "close") {
				t.Fatalf("through %s the client read %q", name, got)
			}
		})
	}

	// http.ErrNotSupported from the writer below reaches the caller as is.
	rec := notSupportedHijacker{httptest.NewRecorder()}
	handoverExit(rec, httptest.NewRequest("GET", "/", nil), func(w http.ResponseWriter, r *http.Request) {
		if _, _, err := http.NewResponseController(w).Hijack(); !errors.Is(err, http.ErrNotSupported) {
			t.Fatalf("through exitWriter: %v, want http.ErrNotSupported", err)
		}
	})
}

type notSupportedHijacker struct{ http.ResponseWriter }

func (notSupportedHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}
