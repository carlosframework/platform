package console

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// signinConsoleOrigin is the logical origin of a TLS fixture's console
// (consoleFixtureOptions.TLS): no port, so a cookie, an OAuth redirect and
// a sign-in target all name the host a browser would.
const signinConsoleOrigin = "https://console.test"

// signinCA is one test's certificate authority: GetCertificate mints a
// leaf for whatever server name the client asks for, so every logical
// host (the console, an app under the apps domain) is served over real
// TLS and trusted only through Pool.
type signinCA struct {
	Pool *x509.CertPool
	cert *x509.Certificate
	key  *ecdsa.PrivateKey

	mu    sync.Mutex
	leafs map[string]*tls.Certificate
}

// newSigninCA mints a CA for this test only.
func newSigninCA(t *testing.T) *signinCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "carlos sign-in test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &signinCA{Pool: pool, cert: cert, key: key, leafs: map[string]*tls.Certificate{}}
}

// ServerConfig is a tls.Config whose GetCertificate mints (once per name)
// a leaf for the requested server name.
func (ca *signinCA) ServerConfig() *tls.Config {
	return &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return ca.leaf(hello.ServerName)
	}}
}

func (ca *signinCA) leaf(name string) (*tls.Certificate, error) {
	if name == "" {
		name = strings.TrimPrefix(signinConsoleOrigin, "https://")
	}
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c := ca.leafs[name]; c != nil {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}
	ca.leafs[name] = c
	return c, nil
}

// newSigninTLSServer starts h over TLS with leafs from ca, closed when the
// test ends. Its URL is the listener's address; a caller maps a logical
// host to it with the dial table.
func newSigninTLSServer(t *testing.T, ca *signinCA, h http.Handler) *httptest.Server {
	t.Helper()
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = ca.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return ts
}

// signinDials maps a logical host on port 443 to a listener's address.
// An entry "*.example.com" covers every name under example.com.
type signinDials struct {
	mu    sync.Mutex
	hosts map[string]string
}

func (d *signinDials) add(host, addr string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hosts[strings.ToLower(host)] = addr
}

// lookup answers the listener address for a dial of hostport, if the table
// names it.
func (d *signinDials) lookup(hostport string) (string, bool) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != "443" {
		return "", false
	}
	host = strings.ToLower(host)
	d.mu.Lock()
	defer d.mu.Unlock()
	if a, ok := d.hosts[host]; ok {
		return a, true
	}
	for pattern, a := range d.hosts {
		if suffix, ok := strings.CutPrefix(pattern, "*"); ok && strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return a, true
		}
	}
	return "", false
}

// useSigninTransport replaces http.DefaultTransport, for the life of the
// test, with a clone that trusts ca and dials the logical hosts in the
// table it answers; every other address dials as before. newBrowser,
// rawReq, cliToken and the console's own clients use the default
// transport, so they all reach the TLS listeners unchanged.
func useSigninTransport(t *testing.T, ca *signinCA) *signinDials {
	t.Helper()
	dials := &signinDials{hosts: map[string]string{}}
	old := http.DefaultTransport
	base, ok := old.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", old)
	}
	tr := base.Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: ca.Pool}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if a, ok := dials.lookup(addr); ok {
			addr = a
		}
		return dialer.DialContext(ctx, network, addr)
	}
	http.DefaultTransport = tr
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		http.DefaultTransport = old
	})
	return dials
}
