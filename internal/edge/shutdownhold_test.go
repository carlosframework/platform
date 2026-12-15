package edge

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// shutdownHoldAnswer is one answer read by shutdownHoldRequest.
type shutdownHoldAnswer struct {
	method      string
	code        int
	body        string
	retryAfter  string
	cache, site string
	took        time.Duration
}

func shutdownHoldRequest(t *testing.T, url, host, method string) shutdownHoldAnswer {
	t.Helper()
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader("a=1")
	}
	req, _ := http.NewRequest(method, url, body)
	req.Host = host
	req.Header.Set("Accept", "text/html")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Errorf("%s: %v", method, err)
		return shutdownHoldAnswer{method: method}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return shutdownHoldAnswer{method: method, code: resp.StatusCode, body: string(b),
		retryAfter: resp.Header.Get("Retry-After"), cache: resp.Header.Get("Cache-Control"),
		site: resp.Header.Get(answerHeader), took: time.Since(start)}
}

// socketRouteEdge is an Edge over one ready route whose app socket does
// not exist: a hub-local instance whose unit has been stopped.
func socketRouteEdge(t *testing.T) (*Edge, *httptest.Server) {
	t.Helper()
	reg := openReg(t)
	sock := filepath.Join(t.TempDir(), "app.sock")
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "service", Socket: sock, Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := newEdge(reg, nil, defaultLocalHold())
	if err != nil {
		t.Fatalf("newEdge: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return e, srv
}

// holdsWaiting makes e report each request's first wait in a local hold.
func holdsWaiting(e *Edge) <-chan struct{} {
	ch := make(chan struct{}, 8)
	e.holdWaiting = func() { ch <- struct{}{} }
	return ch
}

func awaitHolds(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	for range n {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("a request never entered its local hold")
		}
	}
}

// holdAndShutDown sends a GET and a POST, waits until both are in their
// local holds, begins the edge's shutdown and returns the two answers.
func holdAndShutDown(t *testing.T, e *Edge, url, host string) []shutdownHoldAnswer {
	t.Helper()
	waiting := holdsWaiting(e)
	var wg sync.WaitGroup
	answers := make([]shutdownHoldAnswer, 2)
	for i, m := range []string{http.MethodGet, http.MethodPost} {
		wg.Add(1)
		go func() { defer wg.Done(); answers[i] = shutdownHoldRequest(t, url, host, m) }()
	}
	awaitHolds(t, waiting, 2)
	e.beginShutdown()
	wg.Wait()
	return answers
}

// The 2026-12-14 hub restart (#1388): a request to a local instance whose
// socket had gone waited out the 13 s redial window, so the old edge's
// drain ran to its 10 s bound with nothing to serve. Once the shutdown
// has begun nothing in this process brings the socket back, so the held
// request ends at once. On these transports nothing proves the request
// never reached the app (a redial can follow a pooled connection the app
// read from, #1943), so the answer is today's 502, sooner, for GET and
// POST alike.
func TestLocalHoldEndsWhenShutdownBegins(t *testing.T) {
	cases := map[string]func(*testing.T) (*Edge, *httptest.Server){
		"unix socket":  socketRouteEdge,
		"loopback tcp": func(t *testing.T) (*Edge, *httptest.Server) { return holdEdge(t, deadAddr(t), defaultLocalHold()) },
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			e, srv := build(t)
			for _, a := range holdAndShutDown(t, e, srv.URL, "shop.example.com") {
				if a.code != http.StatusBadGateway || a.took > 2*time.Second {
					t.Errorf("%s: %d after %v, want today's 502 at once", a.method, a.code, a.took)
				}
			}
			if a := shutdownHoldRequest(t, srv.URL, "shop.example.com", http.MethodGet); a.code != http.StatusBadGateway || a.took > time.Second {
				t.Errorf("after shutdown: %d after %v, want an immediate 502", a.code, a.took)
			}
		})
	}
}

// A generation route proves non-delivery (appDelivery): a request whose
// app socket has gone gets the closed-admission 503 with Retry-After when
// the shutdown begins, the same page for a page load and a POST.
func TestGenHoldEndsWithTheClosedAdmissionAnswer(t *testing.T) {
	e, _, app := genFixture(t, true, true)
	app.stop()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	for _, a := range holdAndShutDown(t, e, srv.URL, "inst.example.com") {
		if a.code != http.StatusServiceUnavailable || a.retryAfter != "10" || a.cache != "no-store" ||
			a.body != "This service is unavailable. Try again later.\n" || a.site != "admission-closed" {
			t.Errorf("%s: %d %q Retry-After %q Cache-Control %q site %q, want the closed-admission 503",
				a.method, a.code, a.body, a.retryAfter, a.cache, a.site)
		}
		if a.took > 2*time.Second {
			t.Errorf("%s answered after %v: the hold outlived the shutdown", a.method, a.took)
		}
	}
}

// After the shutdown began, a live upstream still serves: only a failed
// dial ends the hold.
func TestLiveGenServesAfterShutdownBegins(t *testing.T) {
	e, _, _ := genFixture(t, true, true)
	e.beginShutdown()
	if rec := serve(t, e, "http://inst.example.com/"); rec.Code != http.StatusOK || rec.Body.String() != "A" {
		t.Fatalf("got %d %q, want the live generation's A", rec.Code, rec.Body.String())
	}
}

// A connect that blocks rather than failing is cut by the shutdown, not
// left to its 13 s deadline.
func TestBlockedDialEndsWhenShutdownBegins(t *testing.T) {
	stop := make(chan struct{})
	ctx := withRequestStop(context.Background(), stop, nil)
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := retryLocalDial(ctx, time.Now().Add(13*time.Second), func(actx context.Context) (net.Conn, error) {
			close(entered)
			<-actx.Done()
			return nil, actx.Err()
		})
		done <- err
	}()
	<-entered
	close(stop)
	select {
	case err := <-done:
		if !errors.Is(err, errShutdownHold) {
			t.Fatalf("got %v, want the shutdown hold", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a blocked dial held past the shutdown")
	}
}

// Without a shutdown the hold is unchanged: a socket that comes back
// within the window is served.
func TestLocalHoldUnchangedWithoutShutdown(t *testing.T) {
	a := deadAddr(t)
	listenLater(t, a, 300*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "back") }))
	_, srv := holdEdge(t, a, defaultLocalHold())
	if code, body := holdGet(t, srv.URL); code != http.StatusOK || body != "back" {
		t.Fatalf("got %d %q, want 200 back", code, body)
	}
}

// Astra R2-1: the shutdown begins between a held request's retry timer and
// its next attempt. No further attempt is made (it would run with no cut
// and could block to the deadline); the hold ends with the last failure.
func TestNoRetryAfterShutdownBegins(t *testing.T) {
	stop := make(chan struct{})
	ctx := context.WithValue(context.Background(), requestStopKey{}, requestStopValue{
		stop:     stop,
		retrying: sync.OnceFunc(func() { close(stop) }),
	})
	attempts := 0
	_, err := retryLocalDial(ctx, time.Now().Add(13*time.Second), func(context.Context) (net.Conn, error) {
		attempts++
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})
	if !errors.Is(err, errShutdownHold) || !errors.Is(err, syscall.ECONNREFUSED) || attempts != 1 {
		t.Fatalf("got %v after %d attempts, want the shutdown hold with the refusal after 1", err, attempts)
	}
}

// Astra R1-7/R2-3: a POST whose body never comes, held for a gone socket.
// The shutdown answer is written at once with Connection: close, and the
// connection ends within the linger bound instead of waiting on the body.
func TestShutdownAnswerDoesNotWaitForTheBody(t *testing.T) {
	cases := []struct {
		name  string
		build func(*testing.T) (*Edge, *httptest.Server, string)
		code  int
	}{
		{"unix socket", func(t *testing.T) (*Edge, *httptest.Server, string) {
			e, srv := socketRouteEdge(t)
			return e, srv, "shop.example.com"
		}, http.StatusBadGateway},
		{"generation", func(t *testing.T) (*Edge, *httptest.Server, string) {
			e, _, app := genFixture(t, true, true)
			app.stop()
			srv := httptest.NewServer(e)
			t.Cleanup(srv.Close)
			return e, srv, "inst.example.com"
		}, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, srv, host := tc.build(t)
			waiting := holdsWaiting(e)
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: "+host+"\r\nContent-Length: 1000\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			awaitHolds(t, waiting, 1)
			began := time.Now()
			e.beginShutdown()
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("read answer: %v", err)
			}
			if took := time.Since(began); took >= exitLingerBound/2 {
				t.Fatalf("answer %v after the shutdown began, want at once", took)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.code || !resp.Close {
				t.Fatalf("got %d close=%v, want %d with Connection: close", resp.StatusCode, resp.Close, tc.code)
			}
			if _, err := br.ReadByte(); err == nil {
				t.Fatal("more bytes after the answer")
			} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("connection still open 10 s after the answer")
			}
			if took := time.Since(began); took > exitLingerBound+500*time.Millisecond {
				t.Fatalf("closed %v after the shutdown began, want within %v", took, exitLingerBound)
			}
		})
	}
}

// Astra R2-2: the proof rule at the answer. A shutdown-ended hold whose
// request is not proven undelivered (a redial after a pooled connection
// the app read from) is today's 502 with no retry advice and is never
// offered to another copy (that branch never calls RefuseBeforeApp); only
// appDelivery's proof (appNotReachedError) earns the closed-admission 503.
func TestShutdownHoldAnswerNeedsProofOfNonDelivery(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
	answer := defaultProxyError(func(*http.Request, error) string { return "" })
	for _, tc := range []struct {
		name       string
		err        error
		code       int
		retryAfter string
	}{
		{"delivery not disproved", &shutdownHoldError{refused}, http.StatusBadGateway, ""},
		{"proven undelivered", &appNotReachedError{&shutdownHoldError{refused}}, http.StatusServiceUnavailable, "10"},
	} {
		for _, method := range []string{"GET", "POST"} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(method, "http://inst.example.com/pay", strings.NewReader("order"))
			answer(w, r, tc.err)
			if w.Code != tc.code || w.Header().Get("Retry-After") != tc.retryAfter {
				t.Errorf("%s %s: %d Retry-After %q, want %d %q", tc.name, method, w.Code, w.Header().Get("Retry-After"), tc.code, tc.retryAfter)
			}
		}
	}
}
