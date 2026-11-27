package edge

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// loginBodyScene is one edge serving one gated route, gated.test, on a
// real net/http server, so per-request read deadlines apply.
func loginBodyScene(t *testing.T) (*Edge, *httptest.Server) {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the app")
	}))
	t.Cleanup(backend.Close)
	hash, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "gated.test", Kind: "service", Status: "ready",
		Addr: backend.Listener.Addr().String(), Gate: hash}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return e, srv
}

// stalledLogin sends a login POST to srv whose Content-Length promises the
// whole form but writes only its first five bytes, and returns the open
// connection.
func stalledLogin(t *testing.T, srv *httptest.Server) net.Conn {
	t.Helper()
	form := url.Values{"password": {"correct horse"}, "next": {"/"}}.Encode()
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: gated.test\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s",
		gate.LoginPath, len(form), form[:5])
	return c
}

func readAnswer(t *testing.T, c net.Conn, within time.Duration) (*http.Response, time.Duration) {
	t.Helper()
	start := time.Now()
	c.SetReadDeadline(start.Add(within))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer within %s: %v", within, err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, time.Since(start)
}

// Hunt H5-M5, the judging edge's half: a login POST to a gated route whose
// body never arrives is answered 413 within bodyReadTimeout, as the
// -tunnel branch's always was, rather than holding its handler (and, when
// it came over a hop, the sending edge's slot) for as long as the client
// likes.
func TestStalledGatedLoginBodyEndsWithinTheBound(t *testing.T) {
	old := bodyReadTimeout
	bodyReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { bodyReadTimeout = old })
	_, srv := loginBodyScene(t)

	resp, elapsed := readAnswer(t, stalledLogin(t, srv), 5*time.Second)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || elapsed > 2*time.Second {
		t.Fatalf("the stalled login: %d after %s, want 413 within the bound (%s)", resp.StatusCode, elapsed, bodyReadTimeout)
	}
}

// Hunt H5-M5, the per-client bound: a client already holding
// bodyReadsPerClient login bodies back is refused the next one at once,
// with the rate limit's 429, while the time bound is still far off.
func TestLoginBodyReadsAreBoundedPerClient(t *testing.T) {
	reads := watchBodyReads(t)
	e, srv := loginBodyScene(t)
	for i := 0; i < bodyReadsPerClient; i++ {
		stalledLogin(t, srv)
	}
	k := huntM5StallKey(t)
	reads.await(t, bodyReadsPerClient)
	if got := e.bodyReadShares().Held(k); got != bodyReadsPerClient {
		t.Fatalf("%d of %d stalled logins are counted against their client", got, bodyReadsPerClient)
	}
	resp, elapsed := readAnswer(t, stalledLogin(t, srv), 5*time.Second)
	if resp.StatusCode != http.StatusTooManyRequests || elapsed > 2*time.Second {
		t.Fatalf("login %d from one client: %d after %s, want 429 at once", bodyReadsPerClient+1, resp.StatusCode, elapsed)
	}
	if got := e.bodyReadShares().Held(k); got != bodyReadsPerClient {
		t.Fatalf("the refused login left %d reads counted, want %d", got, bodyReadsPerClient)
	}
}
