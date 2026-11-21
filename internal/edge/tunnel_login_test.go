package edge

// A login POST on a static -tunnel row (#471 spec §4.5, Task 6 fix rounds
// 1 and 2). The invariant: a login reaches the route whose gate rendered
// its form. The hub resolves `next` against the host's routes, as it does
// for any gated host, and passes the POST down the tunnel only when the
// route `next` selects is the ungated -tunnel row itself, whose box holds
// the gate. A gated target is judged by its own gate at the hub; an
// ungated target that is not that tunnel row answers 404.
//
// The scene: front.example.com is a -tunnel row on the static channel t1,
// whose box (a recorder) is dialed in by the real tunnelclient loop; its
// prefix "paulca" selects gated.example.com (gated at the hub, its own
// password) and its prefix "docs" selects docs.example.com (ungated, not
// a tunnel row).

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	tlFront  = "front.example.com"
	tlTarget = "gated.example.com"
	tlDocs   = "docs.example.com"

	tlFrontPass  = "front password"
	tlTargetPass = "target password"
)

// boxRecorder is the box behind t1: it records every request and its body.
type boxRecorder struct {
	mu   sync.Mutex
	seen []string // "METHOD path body"
	// hold, when set, keeps the box from answering until it closes.
	hold chan struct{}
}

func (b *boxRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	b.seen = append(b.seen, r.Method+" "+r.URL.Path+" "+string(body))
	hold := b.hold
	b.mu.Unlock()
	if hold != nil {
		<-hold
	}
	io.WriteString(w, "the front box")
}

func (b *boxRecorder) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.seen
	b.seen = nil
	return out
}

// tunnelLoginScene builds the hub. frontGate is the -tunnel row's own gate
// at the hub ("" for none). It returns the server, the two hashes, the box
// recorder and how many requests docs.example.com's app saw.
func tunnelLoginScene(t *testing.T, frontGate bool) (srv *httptest.Server, frontHash, targetHash string, box *boxRecorder, docsSeen *string) {
	t.Helper()
	target, _ := cookieEchoBackend(t, "the target app")
	docs, docsSeen := hostEchoBackend(t, "the docs app")
	var err error
	if targetHash, err = gate.Hash(tlTargetPass); err != nil {
		t.Fatal(err)
	}
	if frontHash, err = gate.Hash(tlFrontPass); err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: tlFront, Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOwner, App: "front"},
		// The targets are the front's account's: a prefix never selects a
		// route in another account (pathMatch's same-box guard).
		{Host: tlTarget, Kind: "service", Status: "ready", Addr: target.Listener.Addr().String(), Gate: targetHash, Account: fwdOwner, App: "target"},
		{Host: tlDocs, Kind: "service", Status: "ready", Addr: docs.Listener.Addr().String(), Account: fwdOwner, App: "docs"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if frontGate {
		if err := reg.SetGate(tlFront, frontHash); err != nil {
			t.Fatal(err)
		}
	}
	upsertPath(t, reg, tlFront, "paulca", tlTarget)
	upsertPath(t, reg, tlFront, "docs", tlDocs)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	srv = httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableTunnels(NewTunnelHub(u.Hostname(), map[string]string{"t1": fwdT1Tok}))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if up, ok := e.lookupUpstreamPath(tlFront, "/"); !ok || up.tenancy.Arm != ArmTunnel {
		t.Fatalf("%s is served %v under %+v, want the -tunnel arm", tlFront, ok, up.tenancy)
	}
	box = &boxRecorder{}
	stop := startFakeRemoteHost(t, srv.URL, "t1", fwdT1Tok, box)
	t.Cleanup(stop)
	waitForTunnelState(t, e.tunnels, "t1", "connected", e2eReconnectBound)
	return srv, frontHash, targetHash, box, docsSeen
}

// wantCookieFor checks resp is the gate's 303 to next with a cookie signed
// for host under hash.
func wantCookieFor(t *testing.T, resp *http.Response, next, host, hash, what string) {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != next {
		t.Fatalf("%s: %d -> %q, want 303 -> %s", what, resp.StatusCode, resp.Header.Get("Location"), next)
	}
	c := gateCookie(resp)
	if c == "" || !gate.Verify(c, host, hash, time.Now()) {
		t.Fatalf("%s: cookie %q does not verify for %s", what, c, host)
	}
}

// P1 (Astra re-review 1): an ungated -tunnel front row with a prefix to a
// gated app. The target's password, posted from the target's own form,
// is judged at the hub by the target's gate; it never goes down the
// front's tunnel. A login whose next selects an ungated route that is not
// the tunnel row is a 404 that reaches nothing. Control: a login whose
// next selects the front itself goes down the tunnel to its box, body
// intact.
func TestUngatedTunnelFrontLoginReachesTheGateThatRenderedIt(t *testing.T) {
	srv, _, targetHash, box, docsSeen := tunnelLoginScene(t, false)

	resp := doHost(t, srv, http.MethodGet, tlFront, "/paulca/x", "")
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(b), tlTarget) {
		t.Fatalf("GET /paulca/x: %d, want the target's 401 form", resp.StatusCode)
	}
	if got := box.take(); len(got) != 0 {
		t.Fatalf("the front's box saw %q for the target's prefix", got)
	}

	wantCookieFor(t, postLogin(t, srv, tlFront, tlTargetPass, "/paulca/x"), "/paulca/x", tlTarget, targetHash,
		"the target's password with next on its prefix")
	if got := box.take(); len(got) != 0 {
		t.Fatalf("the target's password went down the front's tunnel: the box saw %q", got)
	}

	if resp := postLogin(t, srv, tlFront, tlTargetPass, "/docs/x"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a login whose next selects the ungated docs route: %d, want 404", resp.StatusCode)
	}
	if got := box.take(); len(got) != 0 || *docsSeen != "" {
		t.Fatalf("a login to the ungated docs route reached the box %q or the docs app %q", got, *docsSeen)
	}

	// Control: next selects the front row itself, whose gate is its box's.
	for _, next := range []string{"/", "/elsewhere"} {
		form := url.Values{"password": {tlFrontPass}, "next": {next}}.Encode()
		resp := postLogin(t, srv, tlFront, tlFrontPass, next)
		if b, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || string(b) != "the front box" {
			t.Fatalf("a login for the front with next %q: %d %q, want the box's answer", next, resp.StatusCode, b)
		}
		if got := box.take(); len(got) != 1 || got[0] != "POST "+gate.LoginPath+" "+form {
			t.Fatalf("the box saw %q, want the login POST with its body intact (%q)", got, form)
		}
	}
}

// M18 (Astra re-review 1): a -tunnel front row gated at the hub, whose
// prefix selects a gated target with another password. The target's
// password with next on the prefix gets a cookie signed for the target:
// the hub resolved next, and the target's gate judged it. Control: the
// front's own password with next on the front gets the front's cookie.
// Neither goes down the tunnel.
func TestHubGatedTunnelFrontPrefixLoginIsJudgedByItsTarget(t *testing.T) {
	srv, frontHash, targetHash, box, _ := tunnelLoginScene(t, true)
	wantCookieFor(t, postLogin(t, srv, tlFront, tlTargetPass, "/paulca/x"), "/paulca/x", tlTarget, targetHash,
		"the target's password with next on its prefix")
	wantCookieFor(t, postLogin(t, srv, tlFront, tlFrontPass, "/"), "/", tlFront, frontHash,
		"control: the front's password with next on the front")
	if got := box.take(); len(got) != 0 {
		t.Fatalf("a login on a hub-gated -tunnel row went down the tunnel: the box saw %q", got)
	}
}

// rawLogin opens a connection to srv and sends a login POST for host
// whose Content-Length is the whole form, but writes only the first sent
// bytes of it (all of it when sent is negative). It returns the connection
// and the form.
func rawLogin(t *testing.T, srv *httptest.Server, host string, sent int) (net.Conn, string) {
	t.Helper()
	form := url.Values{"password": {tlFrontPass}, "next": {"/"}}.Encode()
	if sent < 0 {
		sent = len(form)
	}
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %d\r\n\r\n%s",
		gate.LoginPath, host, len(form), form[:sent])
	return c, form
}

// The login body the hub keeps for a -tunnel row is read under a deadline
// (Astra re-review 2, P2): a client that sends the headers and holds back
// part of a body below the cap gets the 413 within the bound, and the
// handler returns (the whole answer arrives and the connection ends);
// nothing reaches the box. The bound is shortened here.
func TestStalledTunnelLoginBodyEndsWithinTheBound(t *testing.T) {
	old := loginBodyReadTimeout
	loginBodyReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { loginBodyReadTimeout = old })
	srv, _, _, box, _ := tunnelLoginScene(t, false)

	c, form := rawLogin(t, srv, tlFront, 5)
	if len(form) <= 5 || len(form) > gate.MaxFormBody {
		t.Fatalf("the form is %d bytes; want more than the 5 sent and within the %d cap", len(form), gate.MaxFormBody)
	}
	start := time.Now()
	c.SetReadDeadline(start.Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer to the stalled login within 5 s: %v", err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("the answer did not complete: %v", err)
	}
	if elapsed := time.Since(start); resp.StatusCode != http.StatusRequestEntityTooLarge || elapsed > 2*time.Second {
		t.Fatalf("the stalled login: %d after %s, want 413 within the bound (%s) and well inside 2 s", resp.StatusCode, elapsed, loginBodyReadTimeout)
	}
	if got := box.take(); len(got) != 0 {
		t.Fatalf("the box saw %q", got)
	}

	// The same over HTTP/2 on TLS, the production listener's shape: the
	// stream's read deadline ends the stalled body.
	h2 := httptest.NewUnstartedServer(srv.Config.Handler)
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	req, err := http.NewRequest(http.MethodPost, h2.URL+gate.LoginPath, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = tlFront
	req.ContentLength = int64(len(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	go pw.Write([]byte(form[:5])) // and then nothing
	start = time.Now()
	client := h2.Client()
	client.Timeout = 5 * time.Second
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("no HTTP/2 answer to the stalled login within 5 s: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if elapsed := time.Since(start); resp.ProtoMajor != 2 || resp.StatusCode != http.StatusRequestEntityTooLarge || elapsed > 2*time.Second {
		t.Fatalf("the stalled HTTP/2 login: %s %d after %s, want HTTP/2 413 within the bound", resp.Proto, resp.StatusCode, elapsed)
	}
	if got := box.take(); len(got) != 0 {
		t.Fatalf("the box saw %q", got)
	}
}

// The deadline is cleared once the body is in: a login passed down the
// tunnel whose box answers well after the bound is still answered, and
// the connection serves a second request.
func TestPassedLoginOutlivesTheBodyDeadline(t *testing.T) {
	old := loginBodyReadTimeout
	loginBodyReadTimeout = 200 * time.Millisecond
	t.Cleanup(func() { loginBodyReadTimeout = old })
	srv, _, _, box, _ := tunnelLoginScene(t, false)
	hold := make(chan struct{})
	box.mu.Lock()
	box.hold = hold
	box.mu.Unlock()

	c, form := rawLogin(t, srv, tlFront, -1)
	// The one wall-clock wait: the box holds its answer until well past
	// the bound, which is what a deadline left set would cut off. The
	// deadline is the subject, so time has to pass.
	time.Sleep(3 * loginBodyReadTimeout)
	close(hold)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("the passed login: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(b) != "the front box" {
		t.Fatalf("the passed login: %d %q, want the box's answer", resp.StatusCode, b)
	}
	if got := box.take(); len(got) != 1 || got[0] != "POST "+gate.LoginPath+" "+form {
		t.Fatalf("the box saw %q", got)
	}
	fmt.Fprintf(c, "GET /after HTTP/1.1\r\nHost: %s\r\n\r\n", tlFront)
	resp, err = http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("a second request on the connection: %v, %v", resp, err)
	}
}
