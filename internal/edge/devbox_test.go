package edge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
)

// devboxParent is the one wildcard parent these tests run under.
const devboxParent = "devbox.example.com"

// devboxEnv is the environment a devbox runs with: one wildcard parent, a DNS
// provider, nothing else that could add a parent, and ACME pointed at ca.
func devboxEnv(t *testing.T, caURL string) {
	t.Helper()
	t.Setenv("CARLOS_WILDCARD_DOMAINS", devboxParent)
	t.Setenv("PLATFORM_APPS_DOMAIN", "")
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "")
	t.Setenv("CARLOS_CERT_CACHE", "")
	t.Setenv("CARLOS_DNS_PROVIDER", "dnsimple")
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "test-token")
	t.Setenv("CARLOS_ACME_DIRECTORY", caURL)
}

// countingDNS counts present calls. Safe across goroutines, unlike fakeDNS:
// the manager's run loop and a handshake can both reach it.
type countingDNS struct{ presents atomic.Int32 }

func (c *countingDNS) present(context.Context, string, string) (func(context.Context) error, error) {
	c.presents.Add(1)
	return func(context.Context) error { return nil }, nil
}

func TestDevboxRefusesUnspecifiedListenAddr(t *testing.T) {
	ca, requests := countingCA(t)
	devboxEnv(t, ca.URL)
	reg := openReg(t)
	for _, addr := range []string{
		"",
		":443",
		"0.0.0.0:443",
		"[::]:443",
		"[::ffff:0.0.0.0]:443", // the IPv4 wildcard spelled as IPv6: Go binds it as 0.0.0.0
		"localhost:443",        // a name, which could resolve to anything
		"127.0.0.1",            // no port
	} {
		cfg := DevboxConfig{Registry: reg, ListenAddr: addr, CertDir: t.TempDir(), SpoolRoot: t.TempDir()}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := ServeDevbox(ctx, cfg)
		cancel()
		if err == nil {
			t.Errorf("ServeDevbox(ListenAddr %q) = nil, want a refusal", addr)
			continue
		}
		if !strings.Contains(err.Error(), "listen address") {
			t.Errorf("ServeDevbox(ListenAddr %q) = %v, want the listen address refused", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:443", "100.119.180.57:443", "[fd7a:115c:a1e0::1]:443"} {
		if err := checkDevboxListenAddr(addr); err != nil {
			t.Errorf("checkDevboxListenAddr(%q) = %v, want nil", addr, err)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the CA saw %d request(s), want 0", n)
	}
}

func TestDevboxRefusesNoWildcard(t *testing.T) {
	ca, _ := countingCA(t)
	reg := openReg(t)
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"no wildcard domains", map[string]string{"CARLOS_WILDCARD_DOMAINS": ""}},
		// An apps domain alone makes newWildcardFromEnv build a manager, but
		// its parents come from routes, not from the devbox's one parent.
		{"apps domain only", map[string]string{"CARLOS_WILDCARD_DOMAINS": "", "PLATFORM_APPS_DOMAIN": "example.org"}},
		// A domain with no DNS provider: newWildcardFromEnv returns nil.
		{"no dns provider", map[string]string{"CARLOS_DNS_PROVIDER": "", "CARLOS_DNSIMPLE_TOKEN": ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			devboxEnv(t, ca.URL)
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			cfg := DevboxConfig{Registry: reg, ListenAddr: "127.0.0.1:0", CertDir: t.TempDir(), SpoolRoot: t.TempDir()}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := ServeDevbox(ctx, cfg); err == nil || ctx.Err() != nil {
				t.Fatalf("ServeDevbox = %v (ctx %v), want an immediate refusal", err, ctx.Err())
			}
		})
	}
}

// R4: no handshake places an order. The manager's DNS provider counts
// present calls and its ACME directory is a counting server; neither may be
// touched by any name the devbox chain refuses, and the chain never builds
// an autocert.Manager (its account key would land in the cache dir).
func TestDevboxCertForUncoveredNameFails(t *testing.T) {
	ca, requests := countingCA(t)
	t.Setenv("CARLOS_ACME_DIRECTORY", ca.URL) // the seam newWildcardManager reads
	dns := &countingDNS{}
	cacheDir := t.TempDir()
	w := newWildcardManager([]string{devboxParent}, "", func() []string { return nil },
		nil, "", autocert.DirCache(cacheDir), dns)
	if w.directory != ca.URL {
		t.Fatalf("directory = %q, want the counting CA", w.directory)
	}
	w.refresh()
	get := devboxGetCertificate(w)

	refused := []*tls.ClientHelloInfo{
		{ServerName: "other.example.net"},   // not under the parent
		{ServerName: devboxParent},          // the parent apex: a wildcard never covers it
		{ServerName: "app." + devboxParent}, // covered, but no wildcard yet
		{ServerName: "x.app." + devboxParent},
		{ServerName: "app." + devboxParent, SupportedProtos: []string{"acme-tls/1"}},
		{ServerName: ""},
	}
	for _, hello := range refused {
		if c, err := get(hello); err == nil || c != nil {
			t.Errorf("before the wildcard: %q (protos %v) = (%v, %v), want a refusal", hello.ServerName, hello.SupportedProtos, c, err)
		}
	}

	cert, _ := selfSignedWildcard(t, devboxParent, time.Now().Add(60*24*time.Hour))
	w.mu.Lock()
	w.certs[devboxParent] = cert
	w.mu.Unlock()
	if c, err := get(&tls.ClientHelloInfo{ServerName: "app." + devboxParent}); err != nil || c != cert {
		t.Fatalf("covered name with the wildcard = (%v, %v), want the wildcard", c, err)
	}
	for _, hello := range []*tls.ClientHelloInfo{
		{ServerName: "other.example.net"},
		{ServerName: devboxParent},
		{ServerName: "x.app." + devboxParent},
		{ServerName: "app." + devboxParent, SupportedProtos: []string{"acme-tls/1"}},
	} {
		if c, err := get(hello); err == nil || c != nil {
			t.Errorf("with the wildcard: %q (protos %v) = (%v, %v), want a refusal", hello.ServerName, hello.SupportedProtos, c, err)
		}
	}

	if n := dns.presents.Load(); n != 0 {
		t.Errorf("DNS provider saw %d present call(s), want 0", n)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the CA saw %d request(s), want 0", n)
	}
	if entries, err := os.ReadDir(cacheDir); err != nil || len(entries) != 0 {
		t.Errorf("cert cache holds %v (err %v), want nothing: no autocert account, no order", entries, err)
	}
}

func TestDevboxEdgeSwitchesOff(t *testing.T) {
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	spool := t.TempDir()
	e, err := newDevboxEdge(DevboxConfig{Registry: openReg(t), SpoolRoot: spool})
	if err != nil {
		t.Fatal(err)
	}
	if e.cache != nil {
		t.Error("cache is on, want nil")
	}
	if e.guard != guardOff {
		t.Errorf("guard = %v, want guardOff", e.guard)
	}
	if e.rateMode != RateOff {
		t.Errorf("rateMode = %v, want RateOff", e.rateMode)
	}
	if e.localStaticRoot != spool {
		t.Errorf("localStaticRoot = %q, want %q", e.localStaticRoot, spool)
	}
}

// lockedBuffer is a bytes.Buffer safe for the server's goroutines to write
// while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// heldBackend is an upstream whose handler signals entered and then holds
// the request until release is called (or the test ends).
func heldBackend(t *testing.T) (addr string, entered <-chan struct{}, release func()) {
	t.Helper()
	in := make(chan struct{}, 8)
	gate := make(chan struct{})
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in <- struct{}{}
		<-gate
		io.WriteString(w, "held reply")
	}))
	rel := func() { once.Do(func() { close(gate) }) }
	// Release before the server's Close, which waits for its handlers.
	t.Cleanup(ts.Close)
	t.Cleanup(rel)
	return ts.Listener.Addr().String(), in, rel
}

// devboxRun is one ServeDevbox under test: the address it bound, its result,
// the cancel that ends it, the server's error log, and a client that trusts
// the seeded wildcard and dials the bound address whatever the URL's host.
type devboxRun struct {
	addr   string
	done   <-chan error
	cancel context.CancelFunc
	errLog *lockedBuffer
	roots  *x509.CertPool
	client *http.Client
}

// startDevbox seeds the wildcard into a fresh cert cache (so the manager's
// run loop loads it and orders nothing), adds a service route
// slow.<parent> to heldAddr when it is set, and serves on 127.0.0.1:0.
func startDevbox(t *testing.T, heldAddr string, drainTimeout time.Duration) *devboxRun {
	t.Helper()
	return startDevboxOn(t, heldAddr, drainTimeout, nil)
}

// startDevboxOn is startDevbox serving on ln, a listener handed in as
// launchd hands one over, when ln is not nil; ListenAddr is then ln's
// address.
func startDevboxOn(t *testing.T, heldAddr string, drainTimeout time.Duration, ln net.Listener) *devboxRun {
	t.Helper()
	certDir := t.TempDir()
	cert, key := selfSignedWildcard(t, devboxParent, time.Now().Add(60*24*time.Hour))
	raw, err := encodeWildcardPEM(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := autocert.DirCache(certDir).Put(context.Background(), wildcardPEMKey(devboxParent), raw); err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	if heldAddr != "" {
		if err := reg.Upsert(registry.Route{Host: "slow." + devboxParent, Kind: "service", Addr: heldAddr, Status: "ready"}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	errLog := &lockedBuffer{}
	boundAddr := make(chan string, 1)
	done := make(chan error, 1)
	cfg := DevboxConfig{Registry: reg, ListenAddr: "127.0.0.1:0", CertDir: certDir, SpoolRoot: t.TempDir()}
	if ln != nil {
		cfg.ListenAddr, cfg.Listener = ln.Addr().String(), ln
	}
	seams := devboxSeams{
		bound:        func(a net.Addr) { boundAddr <- a.String() },
		errorLog:     log.New(errLog, "", 0),
		drainTimeout: drainTimeout,
	}
	go func() { done <- serveDevbox(ctx, cfg, seams) }()
	run := &devboxRun{done: done, cancel: cancel, errLog: errLog, roots: x509.NewCertPool()}
	select {
	case run.addr = <-boundAddr:
	case err := <-done:
		t.Fatalf("ServeDevbox returned before binding: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("ServeDevbox never bound its listener")
	}
	run.roots.AddCert(cert.Leaf)
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: run.roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, run.addr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	run.client = &http.Client{Transport: tr}

	// The wildcard is served once the run loop's first pass has loaded it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := run.dial("app." + devboxParent)
		if err == nil {
			break
		}
		select {
		case serveErr := <-done:
			t.Fatalf("ServeDevbox returned early: %v", serveErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("covered name never got the cached wildcard: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return run
}

// dial completes (or fails) one TLS handshake with sni, verifying against
// the seeded wildcard.
func (r *devboxRun) dial(sni string) error {
	d := &net.Dialer{Timeout: time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", r.addr, &tls.Config{ServerName: sni, RootCAs: r.roots})
	if err == nil {
		conn.Close()
	}
	return err
}

// heldGet starts GET https://slow.<parent>/ and returns its outcome on a
// channel: the body, or the error.
func (r *devboxRun) heldGet() <-chan string {
	out := make(chan string, 1)
	go func() {
		resp, err := r.client.Get("https://slow." + devboxParent + "/")
		if err != nil {
			out <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			out <- "error: " + err.Error()
			return
		}
		out <- fmt.Sprintf("%d %s", resp.StatusCode, b)
	}()
	return out
}

// End to end: ServeDevbox serves the cached wildcard for a covered name,
// fails the handshake for any other (saying so in its error log), and on
// cancel waits for an in-flight request to finish before it returns nil,
// leaving the port free. The CA is never asked for anything.
func TestDevboxServesTheWildcardAndDrains(t *testing.T) {
	ca, requests := countingCA(t)
	devboxEnv(t, ca.URL)
	heldAddr, entered, release := heldBackend(t)
	run := startDevbox(t, heldAddr, 0)

	for _, sni := range []string{"other.example.net", devboxParent} {
		if err := run.dial(sni); err == nil {
			t.Fatalf("%q completed a handshake", sni)
		}
		want := fmt.Sprintf("edge: devbox: no certificate for %q", sni)
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(run.errLog.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("error log %q lacks %q", run.errLog.String(), want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	reply := run.heldGet()
	select {
	case <-entered:
	case got := <-reply:
		t.Fatalf("held request finished before the backend saw it: %s", got)
	case <-time.After(10 * time.Second):
		t.Fatal("held request never reached the backend")
	}
	run.cancel()
	select {
	case err := <-run.done:
		t.Fatalf("ServeDevbox returned (%v) with a request still in flight", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if got := <-reply; got != "200 held reply" {
		t.Fatalf("in-flight request across the drain = %q, want 200 held reply", got)
	}
	select {
	case err := <-run.done:
		if err != nil {
			t.Fatalf("ServeDevbox after the drain = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ServeDevbox did not return after the drain")
	}
	ln, err := net.Listen("tcp", run.addr)
	if err != nil {
		t.Fatalf("port still held after ServeDevbox returned: %v", err)
	}
	ln.Close()
	if n := requests.Load(); n != 0 {
		t.Fatalf("the CA saw %d request(s), want 0", n)
	}
}

// A drain that runs out of time is not a clean shutdown: ServeDevbox closes
// the connection still in flight and returns an error wrapping Shutdown's.
func TestDevboxDrainTimeoutClosesAndReports(t *testing.T) {
	ca, _ := countingCA(t)
	devboxEnv(t, ca.URL)
	heldAddr, entered, _ := heldBackend(t) // never released: the drain must give up
	run := startDevbox(t, heldAddr, 200*time.Millisecond)

	reply := run.heldGet()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("held request never reached the backend")
	}
	run.cancel()
	select {
	case err := <-run.done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ServeDevbox after a timed-out drain = %v, want an error wrapping %v", err, context.DeadlineExceeded)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeDevbox did not return after its drain timed out")
	}
	select {
	case got := <-reply:
		if !strings.HasPrefix(got, "error: ") {
			t.Fatalf("held request after the forced close = %q, want a connection error", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("held connection was not closed")
	}
}

// Devbox certificates come only from CARLOS_WILDCARD_DOMAINS: either
// variable that would add another parent is refused, even alongside it.
func TestDevboxRefusesExtraParents(t *testing.T) {
	ca, requests := countingCA(t)
	reg := openReg(t)
	for _, name := range []string{"PLATFORM_APPS_DOMAIN", "CARLOS_STEERING_ZONE_ID"} {
		t.Run(name, func(t *testing.T) {
			devboxEnv(t, ca.URL)
			t.Setenv(name, "example.org")
			cfg := DevboxConfig{Registry: reg, ListenAddr: "127.0.0.1:0", CertDir: t.TempDir(), SpoolRoot: t.TempDir()}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := ServeDevbox(ctx, cfg)
			if err == nil || ctx.Err() != nil {
				t.Fatalf("ServeDevbox with %s set = %v (ctx %v), want an immediate refusal", name, err, ctx.Err())
			}
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("ServeDevbox with %s set = %v, want the variable named", name, err)
			}
		})
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the CA saw %d request(s), want 0", n)
	}
}

// A bind failure is an error for the caller, never a log.Fatal: a later task
// runs ServeDevbox beside another server in one process.
func TestDevboxBindFailureIsAnError(t *testing.T) {
	ca, _ := countingCA(t)
	devboxEnv(t, ca.URL)
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = ServeDevbox(ctx, DevboxConfig{Registry: openReg(t), ListenAddr: held.Addr().String(), CertDir: t.TempDir(), SpoolRoot: t.TempDir()})
	if err == nil || ctx.Err() != nil {
		t.Fatalf("ServeDevbox on a held port = %v (ctx %v), want an immediate bind error", err, ctx.Err())
	}
}

// A listener handed in (launchd's, on macOS) is served on as it is: the
// devbox does not bind ListenAddr itself, which would fail here because the
// listener holds that very address. Cancelling closes it.
func TestDevboxUsesGivenListener(t *testing.T) {
	ca, requests := countingCA(t)
	devboxEnv(t, ca.URL)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	run := startDevboxOn(t, "", 0, ln)
	if run.addr != ln.Addr().String() {
		t.Fatalf("served on %s, want the given listener's %s", run.addr, ln.Addr())
	}
	run.cancel()
	select {
	case err := <-run.done:
		if err != nil {
			t.Fatalf("ServeDevbox after cancel = %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ServeDevbox did not return")
	}
	if _, err := ln.Accept(); err == nil {
		t.Fatal("the given listener is still open after ServeDevbox returned")
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the CA saw %d request(s), want 0", n)
	}
}

// fakeListener is a listener on any address, without binding it: binding
// every interface in a test would put a port on the LAN.
type fakeListener struct {
	addr   net.Addr
	closed atomic.Bool
}

func (f *fakeListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (f *fakeListener) Close() error              { f.closed.Store(true); return nil }
func (f *fakeListener) Addr() net.Addr            { return f.addr }

// A listener on any address but ListenAddr is refused before anything is
// served or ordered, with a DevboxListenerError naming both addresses, and
// closed. One on every interface is refused the same way, and says so.
func TestDevboxRefusesListenerOnOtherAddr(t *testing.T) {
	ca, requests := countingCA(t)
	devboxEnv(t, ca.URL)
	tcp := func(ip string, port int) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: port} }
	for _, c := range []struct {
		name        string
		ln          net.Addr
		listen      string
		unspecified bool
	}{
		{"other port", tcp("127.0.0.1", 8443), "127.0.0.1:443", false},
		{"other ip", tcp("127.0.0.2", 443), "127.0.0.1:443", false},
		{"ipv6 for ipv4", tcp("::1", 443), "127.0.0.1:443", false},
		{"every interface", tcp("0.0.0.0", 443), "100.64.0.10:443", true},
		{"every interface, ipv6", tcp("::", 443), "100.64.0.10:443", true},
		{"not tcp", &net.UnixAddr{Name: "/tmp/x.sock", Net: "unix"}, "100.64.0.10:443", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ln := &fakeListener{addr: c.ln}
			cfg := DevboxConfig{Registry: openReg(t), ListenAddr: c.listen, Listener: ln, CertDir: t.TempDir(), SpoolRoot: t.TempDir()}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := ServeDevbox(ctx, cfg)
			var le *DevboxListenerError
			if !errors.As(err, &le) || ctx.Err() != nil {
				t.Fatalf("ServeDevbox = %v (ctx %v), want an immediate DevboxListenerError", err, ctx.Err())
			}
			if le.Addr != c.ln.String() || le.Want != c.listen || le.Unspecified != c.unspecified {
				t.Fatalf("error = %+v, want Addr %s, Want %s, Unspecified %v", *le, c.ln, c.listen, c.unspecified)
			}
			if err := CheckDevboxListener(ln, c.listen); !errors.As(err, &le) {
				t.Fatalf("CheckDevboxListener = %v, want the same refusal", err)
			}
			if !ln.closed.Load() {
				t.Fatal("the refused listener was not closed")
			}
		})
	}
	if err := CheckDevboxListener(&fakeListener{addr: tcp("100.64.0.10", 443)}, "100.64.0.10:443"); err != nil {
		t.Fatalf("CheckDevboxListener on the right address = %v", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the CA saw %d request(s), want 0", n)
	}
}
