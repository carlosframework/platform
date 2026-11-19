package mediahandler

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

// selftestIssuerRoots is a pool holding only the embedded chain's issuer,
// so the tls-roots case passes whatever roots this machine has.
func selftestIssuerRoots(t testing.TB) *x509.CertPool {
	t.Helper()
	rest := selftestS3Chain
	var last *x509.Certificate
	for {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		last = c
	}
	pool := x509.NewCertPool()
	pool.AddCert(last)
	return pool
}

// TestSelftestChainVerifies: the embedded chain is a leaf for the host
// and its issuer, valid at the fixed time, and the case reports which of
// its fixed reasons applies.
func TestSelftestChainVerifies(t *testing.T) {
	if err := verifySelftestChain(selftestS3Chain, selftestIssuerRoots(t)); err != nil {
		t.Fatalf("the chain under its own issuer: %v", err)
	}
	if err := verifySelftestChain(selftestS3Chain, x509.NewCertPool()); err == nil || err.Error() != "no root trusted by this binary can verify S3's certificate" {
		t.Fatalf("no roots at all: %v", err)
	}
	if err := verifySelftestChain([]byte("not a chain"), nil); err == nil || err.Error() != "the embedded S3 chain does not parse" {
		t.Fatalf("garbage: %v", err)
	}
	var out bytes.Buffer
	if err := selftestTLS(&out, x509.NewCertPool()); err == nil || out.String() != "FAIL tls-roots: no root trusted by this binary can verify S3's certificate\n" {
		t.Fatalf("selftestTLS with no roots: %v %q", err, out.String())
	}
	out.Reset()
	if err := selftestTLS(&out, selftestIssuerRoots(t)); err != nil || out.String() != "PASS tls-roots\n" {
		t.Fatalf("selftestTLS: %v %q", err, out.String())
	}
}
