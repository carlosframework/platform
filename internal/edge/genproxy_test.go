package edge

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/unixdial"
)

// fakeGens is a GenSource a test drives by hand: switchTo is plan 3's
// switch as the edge sees it, sleep is a stop.
type fakeGens struct {
	mu      sync.Mutex
	on      bool
	cur     map[string]GenInfo // host -> current generation; absent = no current generation
	last    map[string]uint64  // host -> CacheGen
	asks    int                // AppSocket calls
	retired []func(host, socket string)
	// onServing, when set, runs after every ServingGen answer, with no lock
	// held: a test's way to land a switch between the pool choice and the
	// dial.
	onServing func()
}

func newFakeGens(on bool) *fakeGens {
	return &fakeGens{on: on, cur: map[string]GenInfo{}, last: map[string]uint64{}}
}

func (f *fakeGens) GenerationsOn() bool { return f.on }

func (f *fakeGens) AppSocket(host string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks++
	g, ok := f.cur[host]
	return g.Socket, ok
}

func (f *fakeGens) ServingGen(host string) (GenInfo, bool) {
	f.mu.Lock()
	g, ok := f.cur[host]
	hook := f.onServing
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return g, ok
}

func (f *fakeGens) CacheGen(host string) (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.last[host]
	return n, ok
}

func (f *fakeGens) OnGenRetired(fn func(host, socket string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retired = append(f.retired, fn)
}

// switchTo makes g host's current generation, then tells the retire hooks
// about the one it replaced.
func (f *fakeGens) switchTo(host string, g GenInfo) {
	f.mu.Lock()
	old, had := f.cur[host]
	f.cur[host], f.last[host] = g, g.N
	hooks := append([]func(string, string){}, f.retired...)
	f.mu.Unlock()
	if had {
		for _, fn := range hooks {
			fn(host, old.Socket)
		}
	}
}

// sleep takes host's current generation away and keeps its number for the
// cache, as the activator does at a stop.
func (f *fakeGens) sleep(host string) {
	f.mu.Lock()
	old, had := f.cur[host]
	delete(f.cur, host)
	hooks := append([]func(string, string){}, f.retired...)
	f.mu.Unlock()
	if had {
		for _, fn := range hooks {
			fn(host, old.Socket)
		}
	}
}

func (f *fakeGens) askCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asks
}

// genSockDir is a short directory for generation sockets. Run with
// TMPDIR=/tmp/k: a socket path must stay under sockaddr_un's 108 bytes.
func genSockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// genApp is one generation's process: an HTTP server on a unix socket that
// counts the connections it opened and closed.
type genApp struct {
	sock           string
	ln             net.Listener
	opened, closed atomic.Int64
	srv            *http.Server
}

func startGenApp(t *testing.T, sock string, h http.Handler) *genApp {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix-socket listeners not permitted in this environment: %v", err)
		}
		t.Fatalf("listen %s: %v", sock, err)
	}
	a := &genApp{sock: sock, ln: ln}
	a.srv = &http.Server{Handler: h, ConnState: func(_ net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			a.opened.Add(1)
		case http.StateClosed, http.StateHijacked:
			a.closed.Add(1)
		}
	}}
	go a.srv.Serve(ln)
	t.Cleanup(func() { a.srv.Close() })
	return a
}

// stop is the generation's process exiting: the server and its listener close now,
// so the socket file is unlinked before stop returns (srv.Close alone misses a
// listener Serve has not registered yet, and Serve's late close would unlink the
// path by name, possibly a replacement's socket).
func (a *genApp) stop() { a.srv.Close(); a.ln.Close() }

// body answers b with cache-control cc ("" for none).
func body(b, cc string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if cc != "" {
			w.Header().Set("Cache-Control", cc)
		}
		io.WriteString(w, b)
	})
}

func serve(t *testing.T, h http.Handler, url string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
	return rec
}

// Each retry asks the source again: a dial that races a switch reaches the
// generation that is current by the time it retries.
func TestDialUnixRetryingAsksAgainOnEveryRetry(t *testing.T) {
	dir := genSockDir(t)
	live := startGenApp(t, filepath.Join(dir, "2.sock"), body("B", ""))
	var asks atomic.Int64
	resolve := func() (string, bool) {
		switch asks.Add(1) {
		case 1:
			return "", false // between generations: no current one yet
		case 2:
			return filepath.Join(dir, "1.sock"), true // a retired generation: its file is gone
		default:
			return live.sock, true
		}
	}
	conn, err := dialUnixRetrying(context.Background(), &net.Dialer{}, resolve)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()
	if got := asks.Load(); got != 3 {
		t.Fatalf("resolve asked %d times, want 3 (once per attempt)", got)
	}
}

// A connection to generation n is never reused for n+1, and n's idle
// connections close when it stops being current. The version header names
// the build of the generation that served each request.
func TestAppSocketProxyFollowsTheCurrentGeneration(t *testing.T) {
	dir := genSockDir(t)
	a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
	b := startGenApp(t, filepath.Join(dir, "b.sock"), body("B", ""))
	src := newFakeGens(true)
	pools := NewGenPools()
	src.OnGenRetired(pools.Retire)
	const host = "inst.example.com"
	src.switchTo(host, GenInfo{Socket: a.sock, N: 1, Build: "v1"})
	p := appSocketProxy(host, src, pools)

	for i := 0; i < 2; i++ {
		rec := serve(t, p, "http://inst.example.com/")
		if rec.Body.String() != "A" || rec.Header().Get("X-Carlos-Version") != "v1" {
			t.Fatalf("request %d: %q version %q, want A from v1", i, rec.Body.String(), rec.Header().Get("X-Carlos-Version"))
		}
	}
	if got := a.opened.Load(); got != 1 {
		t.Fatalf("generation 1 saw %d connections, want 1 (keep-alive reused)", got)
	}

	src.switchTo(host, GenInfo{Socket: b.sock, N: 2, Build: "v2"})
	rec := serve(t, p, "http://inst.example.com/")
	if rec.Body.String() != "B" || rec.Header().Get("X-Carlos-Version") != "v2" {
		t.Fatalf("after the switch: %q version %q, want B from v2", rec.Body.String(), rec.Header().Get("X-Carlos-Version"))
	}
	if got := a.opened.Load(); got != 1 {
		t.Fatalf("generation 1 saw %d connections after the switch, want still 1", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for a.closed.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := a.closed.Load(); got != 1 {
		t.Fatalf("generation 1's idle connection was not closed at retirement (closed=%d)", got)
	}
	if got := pools.Len(); got != 1 {
		t.Fatalf("%d pools live, want 1 (the retired one forgotten)", got)
	}
}

// Spec §7.2: the version header and the cache's generation name the
// generation whose connection carried the request. Here the switch lands
// between the pool choice and the dial. With a pool whose dial re-resolves
// AppSocket, the request reached B while it was stamped and tagged as A.
func TestAppSocketProxyAttributesTheConnectionsGeneration(t *testing.T) {
	const host = "inst.example.com"
	// Rev 17: a switch that lands before the dial completes sends the request
	// to the new current generation, even though the retiring one still
	// accepts. Its response is attributed to the generation that served it.
	t.Run("a switch before the dial completes", func(t *testing.T) {
		dir := genSockDir(t)
		a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
		b := startGenApp(t, filepath.Join(dir, "b.sock"), body("B", ""))
		src := newFakeGens(true)
		src.switchTo(host, GenInfo{Socket: a.sock, N: 1, Build: "v1"})
		var once sync.Once
		src.onServing = func() {
			once.Do(func() { src.switchTo(host, GenInfo{Socket: b.sock, N: 2, Build: "v2"}) })
		}
		p := appSocketProxy(host, src, NewGenPools())
		r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, r)
		_, n, _ := servedGen(r)
		if rec.Body.String() != "B" || rec.Header().Get("X-Carlos-Version") != "v2" || n != 2 {
			t.Fatalf("served %q, version %q, generation %d: want B, v2, 2 (retried on the current generation)",
				rec.Body.String(), rec.Header().Get("X-Carlos-Version"), n)
		}
		if got := b.opened.Load(); got < 1 {
			t.Fatal("generation 2 was never reached")
		}
		_ = a
	})
	// A proxied POST streams its body: no GetBody, unknown length. A switch
	// before the dial completes must not turn it into a 502. The generation
	// is settled before a byte of the body is read, so the body goes, whole,
	// to the current generation. Retrying only replayable requests failed it.
	t.Run("a streaming POST across a switch", func(t *testing.T) {
		dir := genSockDir(t)
		a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
		echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			io.WriteString(w, "B:"+string(b))
		})
		b := startGenApp(t, filepath.Join(dir, "b.sock"), echo)
		src := newFakeGens(true)
		src.switchTo(host, GenInfo{Socket: a.sock, N: 1, Build: "v1"})
		var once sync.Once
		src.onServing = func() {
			once.Do(func() {
				a.stop() // generation 1 has gone: its socket file with it
				src.switchTo(host, GenInfo{Socket: b.sock, N: 2, Build: "v2"})
			})
		}
		pr, pw := io.Pipe()
		go func() {
			io.WriteString(pw, "hello, ")
			io.WriteString(pw, "world")
			pw.Close()
		}()
		req := httptest.NewRequest("POST", "http://inst.example.com/form", pr)
		req.ContentLength = -1
		if req.GetBody != nil {
			t.Fatal("fixture: the request must have no GetBody")
		}
		r, _ := withOutcome(req)
		rec := httptest.NewRecorder()
		appSocketProxy(host, src, NewGenPools()).ServeHTTP(rec, r)
		if rec.Code != http.StatusOK || rec.Body.String() != "B:hello, world" || rec.Header().Get("X-Carlos-Version") != "v2" {
			t.Fatalf("status %d, body %q, version %q: want 200, the whole body at generation 2, v2",
				rec.Code, rec.Body.String(), rec.Header().Get("X-Carlos-Version"))
		}
		_ = b
	})
	t.Run("the sampled generation is gone", func(t *testing.T) {
		dir := genSockDir(t)
		a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
		b := startGenApp(t, filepath.Join(dir, "b.sock"), body("B", ""))
		src := newFakeGens(true)
		src.switchTo(host, GenInfo{Socket: a.sock, N: 1, Build: "v1"})
		var once sync.Once
		src.onServing = func() {
			once.Do(func() {
				a.stop() // A has exited: its socket file is gone
				src.switchTo(host, GenInfo{Socket: b.sock, N: 2, Build: "v2"})
			})
		}
		p := appSocketProxy(host, src, NewGenPools())
		r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, r)
		_, n, _ := servedGen(r)
		if rec.Body.String() != "B" || rec.Header().Get("X-Carlos-Version") != "v2" || n != 2 {
			t.Fatalf("served %q, version %q, generation %d: want B, v2, 2 (sent again on the current pool)",
				rec.Body.String(), rec.Header().Get("X-Carlos-Version"), n)
		}
	})
	// A foreign row's generations share one path. Generation 1's pool, chosen
	// an instant before the hold, dials that path after generation 2 has
	// bound it: the connection reaches 2, and a dial that trusts the path
	// stamps 2's response as 1 and keeps the connection in 1's pool.
	t.Run("a foreign row's path now belongs to the replacement", func(t *testing.T) {
		dir := genSockDir(t)
		path := filepath.Join(dir, "canonical.sock")
		a := startGenApp(t, path, body("A", ""))
		src := newFakeGens(true)
		src.switchTo(host, GenInfo{Socket: path, N: 1, Build: "v1"})
		var once sync.Once
		var b *genApp
		src.onServing = func() {
			once.Do(func() {
				a.stop() // the hold stops 1; its socket file goes
				b = startGenApp(t, path, body("B", ""))
				src.switchTo(host, GenInfo{Socket: path, N: 2, Build: "v2"})
			})
		}
		p := appSocketProxy(host, src, NewGenPools())
		r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, r)
		_, n, _ := servedGen(r)
		if rec.Body.String() != "B" || rec.Header().Get("X-Carlos-Version") != "v2" || n != 2 {
			t.Fatalf("served %q, version %q, generation %d: want B, v2, 2 (never attributed to the old generation)",
				rec.Body.String(), rec.Header().Get("X-Carlos-Version"), n)
		}
		if b == nil || b.opened.Load() < 1 {
			t.Fatal("the replacement was never reached")
		}
	})
}

// The generation that carried a request is recorded on its outcome, for the
// cache to tag with.
func TestAppSocketProxyNotesTheServedGeneration(t *testing.T) {
	dir := genSockDir(t)
	a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
	src := newFakeGens(true)
	src.switchTo("inst.example.com", GenInfo{Socket: a.sock, N: 7, Build: "v1"})
	p := appSocketProxy("inst.example.com", src, NewGenPools())
	r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
	p.ServeHTTP(httptest.NewRecorder(), r)
	if host, n, ok := servedGen(r); !ok || host != "inst.example.com" || n != 7 {
		t.Fatalf("servedGen = %q %d %v, want inst.example.com 7", host, n, ok)
	}
}

// With no current generation the request waits inside the dial's window for
// one, then goes the normal way: through that generation's pool, stamped
// with its build and tagged with its number (spec §7.2). An unbound one-shot
// transport returned the response unattributed, with no platform version.
func TestAppSocketProxyWaitsForAGeneration(t *testing.T) {
	dir := genSockDir(t)
	a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
	src := newFakeGens(true)
	pools := NewGenPools()
	p := appSocketProxy("inst.example.com", src, pools)
	go func() {
		time.Sleep(300 * time.Millisecond)
		src.switchTo("inst.example.com", GenInfo{Socket: a.sock, N: 3, Build: "v1"})
	}()
	r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, r)
	if rec.Body.String() != "A" || rec.Header().Get("X-Carlos-Version") != "v1" {
		t.Fatalf("body %q, version %q: want A from v1 once the generation appeared", rec.Body.String(), rec.Header().Get("X-Carlos-Version"))
	}
	if host, n, ok := servedGen(r); !ok || host != "inst.example.com" || n != 3 {
		t.Fatalf("servedGen = %q %d %v, want generation 3", host, n, ok)
	}
	if pools.Len() != 1 {
		t.Fatalf("%d pools, want generation 3's", pools.Len())
	}
}

// A request that sampled generation n before a switch must not leave n's
// pool behind when it resumes after Retire removed it: the pool is only
// published for a generation that is still current. The switch lands at the
// request's own sampling call, the instant between choosing n and asking for
// its pool, and repeats over many generations; the set stays at most one pool
// and every request is served by the generation current when it finished.
func TestGenPoolsRetiredGenerationIsNotRecreated(t *testing.T) {
	const (
		host  = "inst.example.com"
		swaps = 20
	)
	dir := genSockDir(t)
	apps := make([]*genApp, swaps+2)
	for n := 1; n < len(apps); n++ {
		apps[n] = startGenApp(t, filepath.Join(dir, strconv.Itoa(n)+".sock"), body("G"+strconv.Itoa(n), ""))
	}
	info := func(n int) GenInfo {
		return GenInfo{Socket: apps[n].sock, N: uint64(n), Build: "v" + strconv.Itoa(n)}
	}
	src := newFakeGens(true)
	pools := NewGenPools()
	src.OnGenRetired(pools.Retire)
	src.switchTo(host, info(1))
	p := appSocketProxy(host, src, pools)

	for n := 1; n <= swaps; n++ {
		var once sync.Once
		next := n + 1
		src.onServing = func() { once.Do(func() { src.switchTo(host, info(next)) }) }
		r, _ := withOutcome(httptest.NewRequest("GET", "http://inst.example.com/", nil))
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, r)
		want := "G" + strconv.Itoa(next)
		if rec.Body.String() != want || rec.Header().Get("X-Carlos-Version") != "v"+strconv.Itoa(next) {
			t.Fatalf("switch %d: served %q version %q, want %s from v%d",
				n, rec.Body.String(), rec.Header().Get("X-Carlos-Version"), want, next)
		}
		if _, got, _ := servedGen(r); got != uint64(next) {
			t.Fatalf("switch %d: attributed to generation %d, want %d", n, got, next)
		}
		if got := pools.Len(); got > 1 {
			t.Fatalf("switch %d: %d pools live, want at most 1 (a retired generation's pool was recreated)", n, got)
		}
	}
}

// flappingGens answers a different generation on every ServingGen call, so no
// sampled generation is ever still current when its pool is asked for.
type flappingGens struct {
	*fakeGens
	sock string
	n    atomic.Uint64
}

func (f *flappingGens) ServingGen(string) (GenInfo, bool) {
	return GenInfo{Socket: f.sock, N: f.n.Add(1), Build: "v"}, true
}

type closeCounter struct {
	io.Reader
	closed atomic.Int64
}

func (c *closeCounter) Close() error { c.closed.Add(1); return nil }

// A request whose sampled generation is refused again and again does not spin
// and does not leave a pool behind: after a few refusals it gives up with the
// generation-moved error, as exhausted retries do, and its body is released.
func TestGenRoundTripperGivesUpWhenEveryGenerationIsStale(t *testing.T) {
	dir := genSockDir(t)
	a := startGenApp(t, filepath.Join(dir, "a.sock"), body("A", ""))
	src := &flappingGens{fakeGens: newFakeGens(true), sock: a.sock}
	pools := NewGenPools()
	rt := &genRoundTripper{host: "inst.example.com", src: src, pools: pools}
	b := &closeCounter{Reader: strings.NewReader("x")}
	req := httptest.NewRequest("POST", "http://inst.example.com/", b)
	_, err := rt.RoundTrip(req)
	var moved *genMovedError
	if !errors.As(err, &moved) {
		t.Fatalf("RoundTrip error = %v, want a *genMovedError", err)
	}
	if got := pools.Len(); got != 0 {
		t.Fatalf("%d pools live, want none for a generation that was never current", got)
	}
	if got := b.closed.Load(); got != 1 {
		t.Fatalf("body closed %d times, want 1", got)
	}
}

// blockingDialer is a Dialer whose connect never completes: its control
// hook parks until the attempt's context ends, as a stuck dial would.
func blockingDialer() *net.Dialer {
	return &net.Dialer{ControlContext: func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
		<-ctx.Done()
		return ctx.Err()
	}}
}

// An attempt is bounded by the one hold deadline: a dial that blocks gives
// errHoldExpired at the deadline instead of outliving the hold.
func TestDialUnixRetryingAttemptEndsAtTheDeadline(t *testing.T) {
	dir := genSockDir(t)
	resolve := func() (string, bool) { return filepath.Join(dir, "x.sock"), true }
	start := time.Now()
	_, err := dialUnixUntil(context.Background(), start.Add(300*time.Millisecond), blockingDialer(), resolve)
	if !errors.Is(err, errHoldExpired) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want errHoldExpired wrapping DeadlineExceeded", err)
	}
	if took := time.Since(start); took < 250*time.Millisecond || took > 2*time.Second {
		t.Fatalf("returned after %v, want about 300ms", took)
	}
}

func TestDialGenAttemptEndsAtTheDeadline(t *testing.T) {
	dir := genSockDir(t)
	own := GenInfo{Socket: filepath.Join(dir, "x.sock"), N: 1}
	src := newFakeGens(true)
	src.switchTo("inst.example.com", own)
	start := time.Now()
	_, err := dialGenUntil(context.Background(), start.Add(300*time.Millisecond), blockingDialer(), src, "inst.example.com", own)
	if !errors.Is(err, errHoldExpired) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want errHoldExpired wrapping DeadlineExceeded", err)
	}
	if took := time.Since(start); took < 250*time.Millisecond || took > 2*time.Second {
		t.Fatalf("returned after %v, want about 300ms", took)
	}
}

// A dial that outlasts the deadline and then fails for its own reason (a
// listener bound to another path) keeps that reason.
func TestDialGenKeepsUnrelatedErrorAtDeadline(t *testing.T) {
	dir := genSockDir(t)
	own := GenInfo{Socket: filepath.Join(dir, "x.sock"), N: 1}
	src := newFakeGens(true)
	src.switchTo("inst.example.com", own)
	d := &net.Dialer{ControlContext: func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
		<-ctx.Done()
		return unixdial.ErrPeerMismatch
	}}
	_, err := dialGenUntil(context.Background(), time.Now().Add(200*time.Millisecond), d, src, "inst.example.com", own)
	if !errors.Is(err, unixdial.ErrPeerMismatch) {
		t.Fatalf("err = %v, want ErrPeerMismatch", err)
	}
	if errors.Is(err, errHoldExpired) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, an unrelated error is not a hold timeout", err)
	}
}

// An upgraded client can finish sending before the app answers. The
// generation proxy must pass EOF to the app and keep copying its reply.
func TestGenUpgradeHalfClose(t *testing.T) {
	const host = "shop.example.com"
	done := make(chan error, 1)
	app := startGenApp(t, filepath.Join(genSockDir(t), "app.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done <- func() error {
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return err
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"); err != nil {
				return err
			}
			payload, err := io.ReadAll(rw.Reader)
			if err != nil {
				return err
			}
			_, err = io.WriteString(conn, "after EOF: "+string(payload))
			return err
		}()
	}))
	src := newFakeGens(true)
	src.switchTo(host, GenInfo{Socket: app.sock, N: 1})
	proxy := httptest.NewServer(appSocketProxy(host, src, NewGenPools()))
	defer proxy.Close()
	c, br, resp, _, err := rawUpgrade(proxy.URL, host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %d", resp.StatusCode)
	}
	if _, err := io.WriteString(c, "last data"); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(br)
	if appErr := <-done; appErr != nil || err != nil || string(reply) != "after EOF: last data" {
		t.Fatalf("reply %q, client error %v, app error %v", reply, err, appErr)
	}
}
