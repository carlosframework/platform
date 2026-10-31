package console

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Every class the guard refuses, and two public addresses it lets through.
// The IPv4-mapped forms are the ones a v6 socket reports for a v4 peer: they
// must be judged as the v4 address they carry (spec §5.3).
func TestRefusedAddrTable(t *testing.T) {
	refused := []string{
		"127.0.0.1", "127.1.2.3", "::1", // loopback
		"10.0.0.1", "172.16.5.4", "192.168.1.1", "fc00::1", "fd12:3456::1", // RFC 1918, ULA
		"169.254.1.1", "fe80::1", // link-local
		"100.64.0.1", "100.100.1.1", "100.127.255.254", // CGNAT, Tailscale
		"0.0.0.0", "::", // unspecified
		"224.0.0.1", "239.1.2.3", "ff02::1", // multicast
		"169.254.169.254", "fd00:ec2::254", // metadata
		"0.1.2.3",                  // 0.0.0.0/8
		"192.0.0.1", "192.0.0.170", // 192.0.0.0/24
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:100.100.1.1",
		"64:ff9b::a00:1", "64:ff9b::7f00:1", // NAT64 of 10.0.0.1, 127.0.0.1
		"64:ff9b:1::a00:1",          // local-use NAT64
		"::10.0.0.1", "::127.0.0.1", // IPv4-compatible
		"2002:a00:1::1", "2002:7f00:1::", // 6to4 of 10.0.0.1, 127.0.0.1
		"2001:0:4136:e378::1",          // Teredo
		"240.0.0.1", "255.255.255.255", // reserved, broadcast
		"198.18.0.1", "198.19.255.254", // benchmarking
		"fec0::1", // site-local
	}
	for _, s := range refused {
		if !refusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was allowed", s)
		}
	}
	if !refusedAddr(netip.Addr{}) {
		t.Error("the zero Addr was allowed")
	}
	for _, s := range []string{"1.1.1.1", "2606:4700::1111", "::ffff:1.1.1.1", "100.128.0.1", "192.0.1.1",
		"198.20.0.1", "223.255.255.254", "2001:4860:4860::8888"} {
		if refusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s was refused", s)
		}
	}
}

func TestValidConnectorURL(t *testing.T) {
	good := []struct{ kind, raw string }{
		{alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/xyz"},
		{alertConnectorSlack, "https://hooks.slack.com:443/services/T0/B0/xyz"},
		{alertConnectorSlack, "HTTPS://Hooks.Slack.com/services/T0/B0/xyz"},
		{alertConnectorWebhook, "https://alerts.example.com/carlos?k=1"},
		{alertConnectorWebhook, "https://alerts.example.com:443/"},
		{alertConnectorWebhook, "https://1password.example.com/"},
		{alertConnectorWebhook, "https://10.example.com./"},
	}
	for _, c := range good {
		if _, err := validConnectorURL(c.kind, c.raw); err != nil {
			t.Errorf("%s %s: %v", c.kind, c.raw, err)
		}
	}
	bad := []struct{ kind, raw string }{
		{alertConnectorWebhook, "http://alerts.example.com/"},
		{alertConnectorWebhook, "ftp://alerts.example.com/"},
		{alertConnectorWebhook, "https://user:pw@alerts.example.com/"},
		{alertConnectorWebhook, "https://user@alerts.example.com/"},
		{alertConnectorWebhook, "https://alerts.example.com:8443/"},
		{alertConnectorWebhook, "https://alerts.example.com:80/"},
		{alertConnectorWebhook, "https://1.1.1.1/"},
		{alertConnectorWebhook, "https://127.0.0.1/"},
		{alertConnectorWebhook, "https://[::1]/"},
		{alertConnectorWebhook, "https://[2606:4700::1111]/"},
		{alertConnectorWebhook, "https:///path"},
		{alertConnectorWebhook, "https:opaque"},
		{alertConnectorWebhook, "/relative"},
		{alertConnectorWebhook, ""},
		{alertConnectorWebhook, "https://alerts.example.com/\x7f"},
		{alertConnectorSlack, "https://alerts.example.com/services/T0/B0/xyz"},
		{alertConnectorSlack, "https://hooks.slack.com.evil.example/services/x"},
		{alertConnectorSlack, "https://evilhooks.slack.com/services/x"},
		{alertConnectorSlack, "http://hooks.slack.com/services/x"},
		{alertConnectorSlack, "https://hooks.\u017flack.com/services/x"}, // long s folds to s
		{alertConnectorSlack, "https://hoo\u212as.slack.com/services/x"}, // Kelvin sign folds to k
		{alertConnectorWebhook, "https://127.1/"},
		{alertConnectorWebhook, "https://2130706433/"},
		{alertConnectorWebhook, "https://0x7f000001/"},
		{alertConnectorWebhook, "https://0X7F000001/"},
		{alertConnectorWebhook, "https://alerts.example.0x1/"},
		{alertConnectorWebhook, "https://10.0.0.1./"},
		{alertConnectorEmail, "https://alerts.example.com/"},
		{"sms", "https://alerts.example.com/"},
	}
	for _, c := range bad {
		if _, err := validConnectorURL(c.kind, c.raw); err == nil {
			t.Errorf("%s %q was accepted", c.kind, c.raw)
		}
	}
}

// allowLoopback is the test-only relaxation: a guard that refuses all the
// production guard does except loopback, where the test servers live.
func allowLoopback(ip netip.Addr) bool {
	return !ip.Unmap().IsLoopback() && refusedAddr(ip)
}

// pointAlertClientAt returns the client newAlertHTTPClient builds, with its
// dialler fronted by a stand-in resolver that answers every name with srv's
// loopback address. The real dialler, and with it Control, still runs on
// that address, which is what a rebinding name does to it in production.
// srv's certificate is trusted for every name.
func pointAlertClientAt(t *testing.T, srv *httptest.Server, refused func(netip.Addr) bool) *http.Client {
	t.Helper()
	c := newAlertHTTPClient(refused)
	tr := c.Transport.(*http.Transport)
	dial := tr.DialContext
	target := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, target)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com"}
	return c
}

func countingServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if h != nil {
			h(w, r)
		}
	}))
	// The untrusted-certificate case makes the server log a handshake error.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &n
}

// A public name that resolves to loopback at send time is refused in the
// dialler, on the address being connected to, and the far end never sees a
// request.
func TestAlertClientRefusesRebind(t *testing.T) {
	srv, hits := countingServer(t, nil)
	c := pointAlertClientAt(t, srv, refusedAddr)
	got := postAlert(context.Background(), c, alertConnectorWebhook, "https://alerts.example.com/hook", []byte(`{"v":1}`), nil)
	if got != "refused" {
		t.Fatalf("postAlert = %q, want refused", got)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the loopback server saw %d requests", n)
	}
}

// HTTPS_PROXY in the console's environment is never used: a proxy would be
// dialled instead of the destination, and the dial check would vouch for
// the proxy rather than where the POST goes.
func TestAlertClientIgnoresProxyEnv(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(proxy.Close)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	srv, hits := countingServer(t, nil)
	c := pointAlertClientAt(t, srv, allowLoopback)
	if tr := c.Transport.(*http.Transport); tr.Proxy != nil {
		t.Fatal("the alert transport has a Proxy func")
	}
	if got := postAlert(context.Background(), c, alertConnectorWebhook, "https://alerts.example.com/hook", []byte(`{"v":1}`), nil); got != "" {
		t.Fatalf("postAlert = %q, want success", got)
	}
	if n := proxied.Load(); n != 0 {
		t.Fatalf("the proxy saw %d requests", n)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("the destination saw %d requests, want 1", n)
	}
}

// A redirect is the far end's answer, not somewhere to go: following it
// would POST the alert to a host nobody validated.
func TestAlertClientNoRedirect(t *testing.T) {
	srv, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hook" {
			http.Redirect(w, r, "https://alerts.example.com/elsewhere", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	c := pointAlertClientAt(t, srv, allowLoopback)
	got := postAlert(context.Background(), c, alertConnectorWebhook, "https://alerts.example.com/hook", []byte(`{"v":1}`), nil)
	if got != "status 307" {
		t.Fatalf("postAlert = %q, want status 307", got)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("the server saw %d requests, want 1 (the redirect was followed)", n)
	}
}

// No connection to a host a tenant chose is kept between sends: each
// postAlert dials afresh, over HTTP/1.1 and over HTTP/2 alike, so an idle
// connection never outlives its send and every send passes Control.
func TestAlertClientNewConnectionPerSend(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		var accepts atomic.Int32
		var mu sync.Mutex
		var protos []int
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			protos = append(protos, r.ProtoMajor)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		srv.EnableHTTP2 = h2
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				accepts.Add(1)
			}
		}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		c := pointAlertClientAt(t, srv, allowLoopback)
		for i := 0; i < 2; i++ {
			if got := postAlert(context.Background(), c, alertConnectorWebhook, "https://alerts.example.com/hook", []byte(`{"v":1}`), nil); got != "" {
				t.Fatalf("h2=%v send %d = %q", h2, i, got)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		want := 1
		if h2 {
			want = 2
		}
		if len(protos) != 2 || protos[0] != want || protos[1] != want {
			t.Fatalf("h2=%v: requests arrived as HTTP/%v, want HTTP/%d", h2, protos, want)
		}
		if n := accepts.Load(); n != 2 {
			t.Fatalf("h2=%v: two sends opened %d connections, want 2", h2, n)
		}
	}
}

// bigAlertBody is a 1 MiB response body that counts what was read. Finite,
// so a reader with no limit fails the test rather than hanging it.
type bigAlertBody struct{ n int64 }

func (b *bigAlertBody) Read(p []byte) (int, error) {
	if b.n >= 1<<20 {
		return 0, io.EOF
	}
	p = p[:min(int64(len(p)), 1<<20-b.n)]
	for i := range p {
		p[i] = 'x'
	}
	b.n += int64(len(p))
	return len(p), nil
}
func (b *bigAlertBody) Close() error { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPostAlertReadsAtMost1KiB(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusInternalServerError} {
		body := &bigAlertBody{}
		c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Body: body, Header: http.Header{}, Request: r}, nil
		})}
		got := postAlert(context.Background(), c, alertConnectorWebhook, "https://alerts.example.com/hook", []byte(`{"v":1}`), nil)
		if code == http.StatusOK && got != "" {
			t.Fatalf("postAlert = %q on 200", got)
		}
		if code != http.StatusOK && got != "status 500" {
			t.Fatalf("postAlert = %q on 500", got)
		}
		if body.n > 1024 {
			t.Fatalf("read %d bytes of a %d response, want at most 1024", body.n, code)
		}
	}
}

// A failed send is reduced to a category before anyone sees it: the URL,
// whose path is the Slack or webhook secret, is in none of them.
func TestPostAlertErrorHasNoURL(t *testing.T) {
	release := make(chan struct{})
	srv, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	c := pointAlertClientAt(t, srv, allowLoopback)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	raw := "https://alerts.example.com/hooks/sekrit-XYZ?token=sekrit-XYZ"
	got := postAlert(ctx, c, alertConnectorWebhook, raw, []byte(`{"v":1}`), nil)
	if got != "timeout" {
		t.Fatalf("postAlert = %q, want timeout", got)
	}
	if strings.Contains(string(got), "sekrit-XYZ") || strings.Contains(string(got), "example.com") {
		t.Fatalf("the category %q carries the URL", got)
	}
}

// The categories other than refused and timeout, each from the failure that
// produces it.
func TestPostAlertCategories(t *testing.T) {
	ok, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Carlos-Signature") != "t=1,ed25519=x" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"v":1}` {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	hdr := map[string]string{"Carlos-Signature": "t=1,ed25519=x"}
	body := []byte(`{"v":1}`)
	url := "https://alerts.example.com/hook"
	if got := postAlert(context.Background(), pointAlertClientAt(t, ok, allowLoopback), alertConnectorWebhook, url, body, hdr); got != "" {
		t.Errorf("a 204 with the headers and body = %q, want success", got)
	}

	failing, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	if got := postAlert(context.Background(), pointAlertClientAt(t, failing, allowLoopback), alertConnectorWebhook, url, body, nil); got != "status 502" {
		t.Errorf("a 502 = %q", got)
	}

	// Headers past 16 KiB are not read.
	bloated, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Bloat", strings.Repeat("x", 32<<10))
		w.WriteHeader(http.StatusOK)
	})
	if got := postAlert(context.Background(), pointAlertClientAt(t, bloated, allowLoopback), alertConnectorWebhook, url, body, nil); got != "connect" {
		t.Errorf("32 KiB of response headers = %q, want connect", got)
	}

	// A certificate nobody vouches for.
	untrusted := pointAlertClientAt(t, ok, allowLoopback)
	untrusted.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()
	if got := postAlert(context.Background(), untrusted, alertConnectorWebhook, url, body, nil); got != "tls" {
		t.Errorf("an untrusted certificate = %q, want tls", got)
	}

	// Nothing listening.
	closed, _ := countingServer(t, nil)
	nobody := pointAlertClientAt(t, closed, allowLoopback)
	closed.Close()
	if got := postAlert(context.Background(), nobody, alertConnectorWebhook, url, body, nil); got != "connect" {
		t.Errorf("a closed port = %q, want connect", got)
	}

	// Revalidated on every send, whatever was stored.
	for _, raw := range []string{"http://alerts.example.com/hook", "https://alerts.example.com:8443/hook", "https://127.0.0.1/hook"} {
		if got := postAlert(context.Background(), pointAlertClientAt(t, ok, allowLoopback), alertConnectorWebhook, raw, body, nil); got != "invalid" {
			t.Errorf("%s = %q, want invalid", raw, got)
		}
	}
	if got := postAlert(context.Background(), pointAlertClientAt(t, ok, allowLoopback), alertConnectorSlack, url, body, nil); got != "invalid" {
		t.Errorf("a slack send to another host = %q, want invalid", got)
	}
}
