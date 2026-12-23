package edge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// deadConnApp is an app on a unix socket that records every request it
// reads whole, and can close its open connections while it keeps listening,
// as an app's own keep-alive timeout does. take, when set, makes it read at
// most that many bytes of each request after a connection's first and then
// close with no answer.
type deadConnApp struct {
	sock string
	ln   net.Listener
	take atomic.Int64
	// together, when set, holds each request until all it counts are in, so
	// that many connections are open at once.
	together atomic.Pointer[sync.WaitGroup]

	mu       sync.Mutex
	conns    map[net.Conn]bool
	opened   int
	partial  int
	requests []string
}

func startDeadConnApp(t *testing.T, name string) *deadConnApp {
	t.Helper()
	a := &deadConnApp{sock: filepath.Join(genSockDir(t), name), conns: map[net.Conn]bool{}}
	ln, err := net.Listen("unix", a.sock)
	if err != nil {
		t.Fatal(err)
	}
	a.ln = ln
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			a.conns[c] = true
			a.opened++
			a.mu.Unlock()
			go a.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); a.closeConns() })
	return a
}

func (a *deadConnApp) serve(c net.Conn) {
	defer func() {
		c.Close()
		a.mu.Lock()
		delete(a.conns, c)
		a.mu.Unlock()
	}()
	br := bufio.NewReader(c)
	for first := true; ; first = false {
		if n := a.take.Load(); n > 0 && !first {
			if got, _ := c.Read(make([]byte, n)); got > 0 {
				a.mu.Lock()
				a.partial++
				a.mu.Unlock()
			}
			return
		}
		r, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if r.Header.Get("Expect") != "" {
			io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var hs []string
		for _, h := range []http.Header{r.Header, r.Trailer} {
			for k, v := range h {
				hs = append(hs, fmt.Sprintf("%s=%q", k, v))
			}
			hs = append(hs, "|")
		}
		sort.Strings(hs)
		a.mu.Lock()
		a.requests = append(a.requests, fmt.Sprintf("%s %s host=%s length=%d encoding=%v headers=%v body=%d:%x",
			r.Method, r.RequestURI, r.Host, r.ContentLength, r.TransferEncoding, hs, len(body), sha256.Sum256(body)))
		a.mu.Unlock()
		if g := a.together.Load(); g != nil {
			g.Done()
			g.Wait()
		}
		if r.Method == "HEAD" {
			io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
			continue
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}
}

func (a *deadConnApp) closeConns() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for c := range a.conns {
		c.Close()
	}
}

// seen is what the app has read since the warm-up requests.
func (a *deadConnApp) seen() (whole []string, partial, opened int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.requests {
		if !strings.Contains(r, "/warm ") {
			whole = append(whole, r)
		}
	}
	return whole, a.partial, a.opened
}

const deadConnHost = "shop.example.com"

// deadConnRig is the generations proxy behind a real HTTP server, with one
// kept-alive connection to app in its pool. onReuse runs once, when a
// request has been given that connection and before its first byte.
type deadConnRig struct {
	src     *fakeGens
	pools   *GenPools
	proxy   http.Handler
	srv     *httptest.Server
	onReuse func()
	reused  net.Conn // that connection, for onReuse
	armed   atomic.Bool
	gotConn atomic.Pointer[chan struct{}] // raw's: its request has an app connection
	idle    atomic.Int32                  // connections returned to the pool
}

func newDeadConnRig(t *testing.T, app *deadConnApp) *deadConnRig {
	t.Helper()
	r := &deadConnRig{src: newFakeGens(true), pools: NewGenPools()}
	r.src.OnGenRetired(r.pools.Retire)
	r.src.switchTo(deadConnHost, GenInfo{Socket: app.sock, N: 1, Build: "v1"})
	r.proxy = appSocketProxy(deadConnHost, r.src, r.pools)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.proxy.ServeHTTP(w, q.WithContext(r.trace(q.Context())))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *deadConnRig) trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{PutIdleConn: func(err error) {
		if err == nil {
			r.idle.Add(1)
		}
	}, GotConn: func(in httptrace.GotConnInfo) {
		if c := r.gotConn.Load(); c != nil {
			select {
			case *c <- struct{}{}:
			default:
			}
		}
		if in.Reused && r.armed.CompareAndSwap(true, false) {
			r.reused = in.Conn
			r.onReuse()
		}
	}})
}

// raw sends one request byte for byte and returns the status. The bytes
// after the marker "\x00" wait until the request has an app connection, or,
// for one that expects it, until the edge has said 100 Continue.
func (r *deadConnRig) raw(t *testing.T, req string) int {
	t.Helper()
	got := make(chan struct{}, 1)
	r.gotConn.Store(&got)
	c, err := net.Dial("tcp", r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	now, later, wait := strings.Cut(req, "\x00")
	expects := wait && strings.Contains(now, "Expect: 100-continue") // and has not been told
	go func(onConn bool) {
		io.WriteString(c, now)
		if onConn {
			<-got
			io.WriteString(c, later)
		}
	}(wait && !expects)
	br := bufio.NewReader(c)
	for {
		resp, err := http.ReadResponse(br, &http.Request{Method: strings.Fields(req)[0]})
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		if resp.StatusCode == 100 {
			if expects {
				expects = false
				go io.WriteString(c, later)
			}
			continue
		}
		if expects {
			t.Fatalf("answered %d with no 100 Continue", resp.StatusCode)
		}
		return resp.StatusCode
	}
}

func (r *deadConnRig) warm(t *testing.T) {
	t.Helper()
	if code := r.raw(t, "GET /warm HTTP/1.1\r\nHost: shop.example.com\r\n\r\n"); code != 200 {
		t.Fatalf("warm-up: %d", code)
	}
}

func deadConnRequest(line, headers, body string) string {
	return line + " HTTP/1.1\r\nHost: shop.example.com\r\n" + headers + "\r\n" + body
}

func sized(n int) (string, string) {
	b := bytes.Repeat([]byte("0123456789abcdef"), n/16+1)[:n]
	return fmt.Sprintf("Content-Length: %d\r\n", n), string(b)
}

// A request given a kept-alive connection the app has already closed goes to
// the app on another connection, once, and what the app reads is exactly
// what it reads when nothing goes wrong. noticed: the transport has seen the
// close before it writes, which gives a different error from a failed write.
func TestGenDeadConnMovesTheRequestUnchanged(t *testing.T) {
	type c struct{ name, req string }
	cases := []c{
		{"GET", deadConnRequest("GET /a?b=c", "", "")},
		{"HEAD", deadConnRequest("HEAD /a", "", "")},
		{"POST, no body", deadConnRequest("POST /a", "Content-Length: 0\r\n", "")},
		{"DELETE, no body", deadConnRequest("DELETE /a", "", "")},
		{"POST 5 bytes", deadConnRequest("POST /a", "Content-Length: 5\r\n", "order")},
		{"POST 5 bytes, keyed", deadConnRequest("POST /a", "Idempotency-Key: k\r\nContent-Length: 5\r\n", "order")},
		{"PUT 5 bytes", deadConnRequest("PUT /a", "Content-Length: 5\r\n", "order")},
		{"DELETE 5 bytes", deadConnRequest("DELETE /a", "Content-Length: 5\r\n", "order")},
		{"POST chunked", deadConnRequest("POST /a", "Transfer-Encoding: chunked\r\n", "5\r\norder\r\n6\r\n-twice\r\n0\r\n\r\n")},
		{"POST chunked, empty", deadConnRequest("POST /a", "Transfer-Encoding: chunked\r\n", "0\r\n\r\n")},
		{"POST chunked, trailer", deadConnRequest("POST /a", "TE: trailers\r\nTrailer: X-Sum\r\nTransfer-Encoding: chunked\r\n", "5\r\norder\r\n0\r\nX-Sum: 9\r\n\r\n")},
		{"DELETE chunked", deadConnRequest("DELETE /a", "Transfer-Encoding: chunked\r\n", "5\r\norder\r\n0\r\n\r\n")},
		{"POST expecting 100", deadConnRequest("POST /a", "Expect: 100-continue\r\nContent-Length: 5\r\n", "\x00order")},
		{"POST, whole body late", deadConnRequest("POST /a", "Content-Length: 10\r\n", "\x00order-late")},
		{"POST, half the body late", deadConnRequest("POST /a", "Content-Length: 10\r\n", "order\x00-late")},
		{"POST, headers over the write buffer", deadConnRequest("POST /a", "X-Big: "+strings.Repeat("h", 9000)+"\r\nContent-Length: 5\r\n", "order")},
	}
	for _, n := range []int{64 << 10, 64<<10 + 1, 1 << 20} {
		h, b := sized(n)
		cases = append(cases, c{fmt.Sprintf("POST %d bytes", n), deadConnRequest("POST /a", h, b)})
	}
	for _, tc := range cases {
		for _, noticed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noticed=%v", tc.name, noticed), func(t *testing.T) {
				healthy := startDeadConnApp(t, "h.sock")
				hr := newDeadConnRig(t, healthy)
				hr.warm(t)
				if code := hr.raw(t, tc.req); code != 200 {
					t.Fatalf("healthy connection: %d", code)
				}
				want, _, _ := healthy.seen()

				app := startDeadConnApp(t, "d.sock")
				r := newDeadConnRig(t, app)
				r.warm(t)
				r.onReuse = func() {
					app.closeConns()
					if noticed {
						waitFor(t, 5*time.Second, "the transport to notice", func() bool {
							return errors.Is(r.reused.SetDeadline(time.Time{}), net.ErrClosed)
						})
					}
				}
				r.armed.Store(true)
				code := r.raw(t, tc.req)
				got, partial, _ := app.seen()
				if r.armed.Load() {
					t.Fatal("the request never met the kept-alive connection")
				}
				if code != 200 || partial != 0 || len(got) != 1 {
					t.Fatalf("status %d, app read %d whole requests and %d partial; want 200, 1, 0", code, len(got), partial)
				}
				if len(want) != 1 || got[0] != want[0] {
					t.Fatalf("the moved request changed:\n got %s\nwant %s", got[0], want[0])
				}
			})
		}
	}
}

// Once the app has taken a byte the request is never sent again, whatever
// its headers say: today's 502.
func TestGenDeadConnNeverRepeatsAWriteTheAppBegan(t *testing.T) {
	h, big := sized(1 << 20)
	for _, take := range []int64{1, 40, 1 << 20} {
		for _, req := range []string{
			deadConnRequest("POST /a", "Content-Length: 0\r\n", ""),
			deadConnRequest("POST /a", "Content-Length: 5\r\n", "order"),
			deadConnRequest("POST /a", "Idempotency-Key: k\r\nContent-Length: 5\r\n", "order"),
			deadConnRequest("PUT /a", "Transfer-Encoding: chunked\r\n", "5\r\norder\r\n0\r\n\r\n"),
			deadConnRequest("POST /a", h, big),
		} {
			app := startDeadConnApp(t, "p.sock")
			r := newDeadConnRig(t, app)
			app.take.Store(take)
			r.warm(t)
			code := r.raw(t, req)
			whole, partial, opened := app.seen()
			if code != 502 || partial != 1 || len(whole) != 0 || opened != 1 {
				t.Errorf("take %d, %.40q: status %d, partial %d, whole %d, connections %d; want 502, 1, 0, 1", take, req, code, partial, len(whole), opened)
			}
		}
	}
}

// net/http reads one byte of an unknown-length DELETE body that names no
// transfer encoding (one that came over HTTP/2), in a goroutine of its own,
// before it writes anything. That read can outlive the attempt, so the
// request is not moved: 502, and the app sees nothing of it.
func TestGenDeadConnLeavesABodyAlreadyBeingRead(t *testing.T) {
	for _, name := range []string{"ready", "slow"} {
		t.Run(name, func(t *testing.T) {
			app := startDeadConnApp(t, "d.sock")
			r := newDeadConnRig(t, app)
			r.warm(t)
			// The app closes once the probe has begun, so before any write.
			answered := make(chan struct{})
			body := &onFirstRead{Reader: strings.NewReader("order"), do: func() {
				app.closeConns()
				if name == "slow" {
					<-answered // outlives the attempt
				}
			}}
			req := httptest.NewRequestWithContext(t.Context(), "DELETE", "http://"+deadConnHost+"/a", body)
			req.ContentLength = -1
			w := httptest.NewRecorder()
			r.proxy.ServeHTTP(w, req)
			close(answered)
			if whole, partial, opened := app.seen(); w.Code != 502 || len(whole) != 0 || partial != 0 || opened != 1 {
				t.Fatalf("status %d, app read %d whole and %d partial on %d connections; want 502, 0, 0, 1", w.Code, len(whole), partial, opened)
			}
		})
	}
}

type onFirstRead struct {
	io.Reader
	once sync.Once
	do   func()
}

func (r *onFirstRead) Read(p []byte) (int, error) {
	r.once.Do(r.do)
	return r.Reader.Read(p)
}

// An attempt that is over can no longer take from the body: a read it makes
// late fails without touching the next attempt's bytes, and a read it had
// already begun means there is no next attempt.
func TestHeldBodyAttemptIsCutOff(t *testing.T) {
	src := &closeCounter{Reader: strings.NewReader("order")}
	first := &heldBody{rc: src}
	first.Close() // a failed attempt's close
	next, ok := first.next()
	if !ok {
		t.Fatal("an unread body was not handed on")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if n, err := first.Read(make([]byte, 1)); n != 0 || err == nil {
				t.Errorf("a finished attempt read %d bytes, %v", n, err)
			}
			first.Close()
		})
	}
	got, err := io.ReadAll(next)
	wg.Wait()
	if string(got) != "order" || err != nil {
		t.Fatalf("the next attempt read %q, %v", got, err)
	}
	if n := src.closed.Load(); n != 0 {
		t.Fatalf("a finished attempt closed the body")
	}

	// An answer that came before the body was read: the transport's Close,
	// made before or after it, reaches the body, once.
	for _, early := range []bool{true, false} {
		src := &closeCounter{Reader: strings.NewReader("order")}
		b := &heldBody{rc: &bodyCloser{ReadCloser: src}}
		if early {
			b.Close()
		}
		b.settle()
		if !early {
			b.Close()
		}
		if n := src.closed.Load(); n != 1 {
			t.Fatalf("early %v: an answered request's unread body was closed %d times, want 1", early, n)
		}
	}

	pr, pw := io.Pipe()
	blocked := &heldBody{rc: pr}
	reading := make(chan struct{})
	done := make(chan struct{})
	go func() { close(reading); blocked.Read(make([]byte, 1)); close(done) }()
	<-reading
	waitFor(t, 5*time.Second, "the read to begin", blocked.wasRead)
	if _, ok := blocked.next(); ok {
		t.Fatal("a body with a read in flight was handed on")
	}
	pw.Close()
	<-done
}

// The body is closed exactly once on every way out.
func TestGenDeadConnClosesTheBodyOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		take    int64
		onReuse func(app *deadConnApp, cancel func())
		ok      bool
	}{
		{"healthy", 0, func(*deadConnApp, func()) {}, true},
		{"moved", 0, func(app *deadConnApp, _ func()) { app.closeConns() }, true},
		{"part taken", 1, func(*deadConnApp, func()) {}, false},
		{"client gone", 0, func(app *deadConnApp, cancel func()) { cancel(); app.closeConns() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := startDeadConnApp(t, "d.sock")
			app.take.Store(tc.take)
			r := newDeadConnRig(t, app)
			r.warm(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.onReuse = func() { tc.onReuse(app, cancel) }
			r.armed.Store(true)
			b := &closeCounter{Reader: strings.NewReader("order")}
			req := httptest.NewRequestWithContext(r.trace(ctx), "POST", "http://carlos/a", b) // the proxy's own URL host, so the same pool
			req.ContentLength = 5
			resp, err := (&genRoundTripper{host: deadConnHost, src: r.src, pools: r.pools}).RoundTrip(req)
			if (err == nil) != tc.ok || r.armed.Load() {
				t.Fatalf("RoundTrip error %v, kept-alive connection unused %v", err, r.armed.Load())
			}
			if resp != nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			waitFor(t, 5*time.Second, "the body to be closed", func() bool { return b.closed.Load() > 0 })
			if n := b.closed.Load(); n != 1 {
				t.Fatalf("body closed %d times, want 1", n)
			}
		})
	}
}

// A client that has gone gets no second attempt.
func TestGenDeadConnStopsWhenTheClientHasGone(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	r.warm(t)
	ctx, cancel := context.WithCancel(t.Context())
	r.onReuse = func() { app.closeConns(); cancel() }
	r.armed.Store(true)
	r.proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(r.trace(ctx), "POST", "http://"+deadConnHost+"/a", strings.NewReader("order")))
	r.pools.lost.mu.Lock()
	n := r.pools.lost.n
	r.pools.lost.mu.Unlock()
	if whole, partial, opened := app.seen(); len(whole)+partial != 0 || opened != 1 || n != (lostCounts{}) {
		t.Fatalf("app read %d whole, %d partial on %d connections after the client left, counted %+v; want 0, 0, 1 and nothing", len(whole), partial, opened, n)
	}
}

// A switch between the attempts sends the request to the new generation and
// never back to the retired one.
func TestGenDeadConnFollowsASwitch(t *testing.T) {
	old, next := startDeadConnApp(t, "1.sock"), startDeadConnApp(t, "2.sock")
	r := newDeadConnRig(t, old)
	r.warm(t)
	r.onReuse = func() {
		old.closeConns()
		r.src.switchTo(deadConnHost, GenInfo{Socket: next.sock, N: 2, Build: "v2"})
	}
	r.armed.Store(true)
	code := r.raw(t, deadConnRequest("POST /a", "Content-Length: 5\r\n", "order"))
	was, _, opened := old.seen()
	now, _, _ := next.seen()
	if code != 200 || len(was) != 0 || opened != 1 || len(now) != 1 {
		t.Fatalf("status %d, retired generation read %d on %d connections, new one read %d; want 200, 0, 1, 1", code, len(was), opened, len(now))
	}
}

// An app that closes every connection unread gets a bounded number of tries.
func TestGenDeadConnTriesAreBounded(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	r.warm(t)
	var dials atomic.Int32
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(in httptrace.GotConnInfo) {
		dials.Add(1)
		app.closeConns()
		in.Conn.Close()
	}})
	w := httptest.NewRecorder()
	r.proxy.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "http://"+deadConnHost+"/a", strings.NewReader("order")))
	if whole, _, _ := app.seen(); w.Code != 502 || len(whole) != 0 || dials.Load() != 2 {
		t.Fatalf("status %d, app read %d, connections tried %d; want 502, 0 and the dead one plus one fresh", w.Code, len(whole), dials.Load())
	}
}

// However many kept-alive connections are dead, one request leaves at most
// genDeadConns of them.
func TestGenDeadConnMovesAreBounded(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	gp, _ := r.pools.pool(deadConnHost, GenInfo{Socket: app.sock, N: 1}, r.src)
	const kept = genDeadConns + 3
	gp.tr.MaxIdleConnsPerHost = kept
	var all sync.WaitGroup
	all.Add(kept)
	app.together.Store(&all)
	var warm sync.WaitGroup
	for range kept {
		warm.Go(func() {
			w := httptest.NewRecorder()
			r.proxy.ServeHTTP(w, httptest.NewRequestWithContext(r.trace(t.Context()), "GET", "http://"+deadConnHost+"/warm", nil))
			if w.Code != 200 {
				t.Errorf("warm-up: %d", w.Code)
			}
		})
	}
	warm.Wait()
	app.together.Store(nil)
	waitFor(t, 5*time.Second, "every connection to be kept", func() bool { return r.idle.Load() == kept })
	var reused, fresh atomic.Int32
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(in httptrace.GotConnInfo) {
		if in.Reused {
			reused.Add(1)
		} else {
			fresh.Add(1)
		}
		in.Conn.Close()
	}})
	w := httptest.NewRecorder()
	r.proxy.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "http://"+deadConnHost+"/a", strings.NewReader("order")))
	if whole, _, _ := app.seen(); w.Code != 502 || len(whole) != 0 || reused.Load() != genDeadConns+1 || fresh.Load() != 0 {
		t.Fatalf("status %d, app read %d, %d kept and %d fresh connections tried; want 502, 0, %d and 0", w.Code, len(whole), reused.Load(), fresh.Load(), genDeadConns+1)
	}
}

// An app that is down when the request moves gets the dial hold every
// request has, so one that is back inside it still serves the write.
func TestGenDeadConnWaitsInTheDialHold(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	r.warm(t)
	var got atomic.Int32
	r.onReuse = func() {
		app.ln.Close()
		app.closeConns()
		time.AfterFunc(400*time.Millisecond, func() {
			ln, err := net.Listen("unix", app.sock)
			if err != nil {
				return // the request's own failure says so
			}
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if b, _ := io.ReadAll(q.Body); string(b) == "order" {
					got.Add(1)
				}
			})}
			t.Cleanup(func() { srv.Close() })
			srv.Serve(ln)
		})
	}
	r.armed.Store(true)
	if code := r.raw(t, deadConnRequest("POST /a", "Content-Length: 5\r\n", "order")); code != 200 || got.Load() != 1 {
		t.Fatalf("status %d, delivered %d; want 200 and once", code, got.Load())
	}
}

// An inbound body that fails partway is the client's failure: one attempt.
func TestGenBodyErrorIsNotRetried(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	r.warm(t)
	broken := io.MultiReader(strings.NewReader("ord"), errReader{errors.New("client broke off")})
	req := httptest.NewRequestWithContext(t.Context(), "POST", "http://"+deadConnHost+"/a", io.NopCloser(broken))
	req.ContentLength = 5
	w := httptest.NewRecorder()
	r.proxy.ServeHTTP(w, req)
	if whole, _, opened := app.seen(); w.Code != 502 || len(whole) != 0 || opened != 1 {
		t.Fatalf("status %d, app read %d whole on %d connections; want 502, 0, 1", w.Code, len(whole), opened)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// An upgrade keeps the answer it has always had.
func TestGenDeadConnLeavesUpgradesAlone(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	r.warm(t)
	r.onReuse = app.closeConns
	r.armed.Store(true)
	code := r.raw(t, deadConnRequest("POST /a", "Connection: Upgrade\r\nUpgrade: custom\r\nContent-Length: 5\r\n", "order"))
	if whole, _, _ := app.seen(); code != 502 || len(whole) != 0 {
		t.Fatalf("status %d, app read %d; want today's 502 and 0", code, len(whole))
	}
}

// What happened to requests on lost app connections reaches the log as
// counts, at most one line a window and with nothing of the request in it.
func TestGenDeadConnIsCounted(t *testing.T) {
	app := startDeadConnApp(t, "d.sock")
	r := newDeadConnRig(t, app)
	lines := make(chan string, 9)
	r.pools.lost.every = time.Second
	r.pools.lost.logf = func(f string, a ...any) { lines <- fmt.Sprintf(f, a...) }
	post := deadConnRequest("POST /secret-path", "Content-Length: 5\r\n", "order")
	send := func(req string, onReuse func(), want int) {
		t.Helper()
		r.armed.Store(false)
		r.warm(t)
		r.onReuse = onReuse
		r.armed.Store(true)
		if code := r.raw(t, req); code != want || r.armed.Load() {
			t.Fatalf("status %d, want %d; kept-alive connection unused %v", code, want, r.armed.Load())
		}
	}
	send(post, app.closeConns, 200)
	send(post, app.closeConns, 200)
	// Moved, and then the new connection cannot be made: a 502, not a rescue.
	hidden := app.sock + ".away"
	send(post, func() {
		if err := errors.Join(os.Rename(app.sock, hidden), os.Symlink(app.sock, app.sock)); err != nil {
			t.Error(err)
		}
		app.closeConns()
	}, 502)
	if err := errors.Join(os.Remove(app.sock), os.Rename(hidden, app.sock)); err != nil {
		t.Fatal(err)
	}
	send(deadConnRequest("POST /secret-path", "Connection: Upgrade\r\nUpgrade: x\r\nContent-Length: 5\r\n", "order"), app.closeConns, 502)
	// The visitor's own broken body is not a lost app
	// connection, moved first or not.
	for _, moved := range []bool{false, true} {
		r.warm(t)
		r.onReuse = app.closeConns
		r.armed.Store(moved)
		broken := httptest.NewRequestWithContext(r.trace(t.Context()), "POST", "http://"+deadConnHost+"/a", io.NopCloser(io.MultiReader(strings.NewReader("ord"), errReader{errors.New("client broke off")})))
		broken.ContentLength = 5
		r.proxy.ServeHTTP(httptest.NewRecorder(), broken)
		if r.armed.Load() {
			t.Fatal("the kept-alive connection was not used")
		}
	}
	// Last: the app takes a byte of the next request on a kept connection.
	app.take.Store(1)
	r.warm(t)
	if code := r.raw(t, post); code != 502 {
		t.Fatalf("status %d, want 502", code)
	}

	want := "edge: app connections lost under a request in the last 1s: 2 served on another connection, 2 answered 502 with nothing sent, 1 answered 502 after part was sent"
	select {
	case got := <-lines:
		if got != want {
			t.Fatalf("logged\n %s\nwant\n %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing logged")
	}
	select {
	case got := <-lines:
		t.Fatalf("a second line with nothing new: %s", got)
	case <-time.After(1500 * time.Millisecond):
	}
}
