//go:build linux

package edge

// The trusted child (#471 plan P1-1). The witnesses run the real
// tunnelclient.Loop over real TLS, and Dial verifies the hub's certificate
// against the system pool: it builds its own tls.Config with no RootCAs
// (internal/tunnelclient/tunnelclient.go). There is no production seam to
// trust a test CA, and none is added. Instead the test re-runs its own
// binary as a child process with SSL_CERT_FILE naming a fixture CA. Go's
// Linux pool reads that variable when it first loads, and the variable is
// set before the child starts, so before anything in it loads the roots.
// Verification stays on: TestTrustedChildIsNeeded shows a child trusting
// an unrelated CA never connects.
//
// Linux only: macOS and Windows do not read SSL_CERT_FILE. CI runs Linux.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	trustedChildEnv = "CARLOS_TEST_TRUSTED_CHILD"
	trustedCertEnv  = "CARLOS_TEST_TRUSTED_CERT"
	trustedKeyEnv   = "CARLOS_TEST_TRUSTED_KEY"
)

// tlsFixture is a fresh CA and a leaf it signed for 127.0.0.1, ::1,
// example.com and *.example.com. ServerTLS serves the leaf; it is set only
// in the child.
type tlsFixture struct {
	CAFile, CertFile, KeyFile string
	ServerTLS                 *tls.Config
}

// newTLSFixture writes a fresh ECDSA CA (ca.pem) and a leaf it signed
// (leaf.pem, leaf-key.pem) into dir.
func newTLSFixture(t *testing.T, dir string) tlsFixture {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "carlos test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
		DNSNames:     []string{"example.com", "*.example.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	fx := tlsFixture{
		CAFile:   filepath.Join(dir, "ca.pem"),
		CertFile: filepath.Join(dir, "leaf.pem"),
		KeyFile:  filepath.Join(dir, "leaf-key.pem"),
	}
	for path, block := range map[string]*pem.Block{
		fx.CAFile:   {Type: "CERTIFICATE", Bytes: caDER},
		fx.CertFile: {Type: "CERTIFICATE", Bytes: leafDER},
		fx.KeyFile:  {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

// runTrustedChild is the first statement of every test that runs the real
// Loop over TLS: `child, fx := runTrustedChild(t); if !child { return }`.
//
// In the parent (CARLOS_TEST_TRUSTED_CHILD unset) it writes a fixture,
// runs this test again in a child process whose SSL_CERT_FILE is the
// fixture's CA and whose SSL_CERT_DIR is empty, streams the child's output
// into t.Log, fails the test if the child fails, and returns false. In the
// child it returns true and the fixture, whose ServerTLS the hub serves.
func runTrustedChild(t *testing.T) (child bool, fx tlsFixture) {
	t.Helper()
	return runChild(t, false)
}

// runChild is runTrustedChild; with wrongCA the child trusts a second,
// unrelated CA instead of the one that signed the leaf.
func runChild(t *testing.T, wrongCA bool) (bool, tlsFixture) {
	t.Helper()
	if os.Getenv(trustedChildEnv) == "1" {
		cert, err := tls.LoadX509KeyPair(os.Getenv(trustedCertEnv), os.Getenv(trustedKeyEnv))
		if err != nil {
			t.Fatalf("trusted child: the leaf: %v", err)
		}
		return true, tlsFixture{
			CertFile:  os.Getenv(trustedCertEnv),
			KeyFile:   os.Getenv(trustedKeyEnv),
			ServerTLS: &tls.Config{Certificates: []tls.Certificate{cert}},
		}
	}
	fx := newTLSFixture(t, t.TempDir())
	trust := fx.CAFile
	if wrongCA {
		trust = newTLSFixture(t, t.TempDir()).CAFile
	}
	// The child is bounded by this test's deadline: it gets its own
	// -test.timeout inside it (so a hung child dumps its goroutines and
	// exits first), and the context kills it shortly before the parent's
	// own timeout would fire. Wait reaps it on every path.
	ctx, cancel := context.WithCancel(context.Background())
	var childTimeout time.Duration
	if d, ok := t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(context.Background(), d.Add(-childKillMargin))
		childTimeout = max(time.Until(d)-childTimeoutMargin, time.Second)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], childArgs(t, childTimeout)...)
	cmd.WaitDelay = 5 * time.Second // pipes and the reap after a kill
	cmd.Env = append(os.Environ(),
		"SSL_CERT_FILE="+trust,
		"SSL_CERT_DIR="+t.TempDir(),
		trustedChildEnv+"=1",
		trustedCertEnv+"="+fx.CertFile,
		trustedKeyEnv+"="+fx.KeyFile,
	)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		t.Log(sc.Text())
	}
	scanErr := sc.Err()
	if scanErr != nil {
		// Nothing reads the pipe any more: a child still writing would
		// block on it, so end it here; Wait below reaps it.
		cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	switch {
	case scanErr != nil:
		t.Fatalf("reading the trusted child's output: %v (child: %v)", scanErr, waitErr)
	case ctx.Err() != nil:
		t.Fatalf("the trusted child was killed at this test's deadline: %v", waitErr)
	case waitErr != nil:
		t.Fatalf("the trusted child failed: %v", waitErr)
	}
	return false, fx
}

// childKillMargin is how long before the parent test's deadline the child
// is killed; childTimeoutMargin how much earlier the child's own
// -test.timeout fires, so it can report a hang itself.
const (
	childKillMargin    = 10 * time.Second
	childTimeoutMargin = 20 * time.Second
)

// childArgs runs this test, and the sub-tests the parent's -test.run
// selects under it, once and verbosely, within timeout (0: the default).
func childArgs(t *testing.T, timeout time.Duration) []string {
	pattern := "^" + t.Name() + "$"
	if f := flag.Lookup("test.run"); f != nil {
		if _, sub, ok := strings.Cut(f.Value.String(), "/"); ok && sub != "" {
			pattern += "/" + sub
		}
	}
	args := []string{"-test.run", pattern, "-test.count=1", "-test.v"}
	if testing.Short() {
		args = append(args, "-test.short")
	}
	if timeout > 0 {
		args = append(args, "-test.timeout="+timeout.String())
	}
	return args
}
