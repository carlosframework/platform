package mediahandler

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// tlsChildEnv names the mode a re-executed test binary runs
// TestTransfersVerifyTLSWithTheProductionClient's child in.
const tlsChildEnv = "MEDIA_TEST_TLS_CHILD"

// TestTransfersVerifyTLSWithTheProductionClient (branch review round 1,
// P1-B): the source GET and an output PUT reach an HTTPS store through
// the client production builds (Config.HTTP nil), which verifies the
// store's certificate against the process's roots exactly as the engine
// gets them: Go loads them once, from SSL_CERT_FILE and SSL_CERT_DIR
// here, in a fresh process that has made no TLS connection before. A
// store whose certificate no root signs gets no request at all.
func TestTransfersVerifyTLSWithTheProductionClient(t *testing.T) {
	if mode := os.Getenv(tlsChildEnv); mode != "" {
		tlsChild(t, mode)
		return
	}
	for _, mode := range []string{"trusted", "untrusted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTransfersVerifyTLSWithTheProductionClient$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), tlsChildEnv+"="+mode)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "--- PASS: TestTransfersVerifyTLSWithTheProductionClient") {
				t.Fatalf("child %s: %v\n%s", mode, err, out)
			}
		})
	}
}

// tlsChild is the child's half: an HTTPS store, the roots Go will load,
// then one download and one upload with the production client.
func tlsChild(t *testing.T, mode string) {
	h := newHarness(t)
	h.s = newS3On(t, h.clock, httptest.NewTLSServer)
	root := h.s.srv.Certificate()
	if mode == "untrusted" {
		root = selfSigned(t)
	}
	dir := t.TempDir()
	rootsFile := filepath.Join(dir, "roots.pem")
	if err := os.WriteFile(rootsFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(dir, "no-certs")
	if err := os.Mkdir(none, 0o700); err != nil {
		t.Fatal(err)
	}
	// Before any TLS in this process: Go reads both once, at its first
	// verification, as it does in the engine's task.
	t.Setenv("SSL_CERT_FILE", rootsFile)
	t.Setenv("SSL_CERT_DIR", none)

	cfg := h.cfg
	cfg.HTTP = nil // production's client: defaultHTTPClient
	data := bytes.Repeat([]byte("source over https "), 4096)
	p := h.s.payload(t, media.PresetVideo720p, data, 8*mib)
	if !strings.HasPrefix(p.Transfers.Source.URL, "https://") {
		t.Fatalf("the source is not on HTTPS: %s", p.Transfers.Source.URL)
	}
	dst := filepath.Join(dir, "source")
	err := Download(context.Background(), cfg, p, dst)
	if mode == "untrusted" {
		if err == nil {
			t.Fatal("a store whose certificate no root signs served the source")
		}
		if n := len(h.s.Requests()); n != 0 {
			t.Fatalf("%d requests reached a store whose certificate no root signs", n)
		}
		return
	}
	if err != nil {
		t.Fatalf("download over HTTPS: %v; logs %q", err, h.Logs())
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes, %v", len(got), err)
	}
	out := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(out, []byte("an output over https"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Upload(context.Background(), cfg, p, p.Transfers.Outputs[0], out); err != nil {
		t.Fatalf("upload over HTTPS: %v; logs %q", err, h.Logs())
	}
	if got, _ := h.s.Object(outPrefix + "video.mp4"); string(got) != "an output over https" {
		t.Fatalf("stored output %q", got)
	}
}

// selfSigned is a certificate for 127.0.0.1 no store here is served with.
func selfSigned(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "another store"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
