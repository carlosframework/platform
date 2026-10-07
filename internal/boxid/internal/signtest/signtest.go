// Package signtest stands in for AWS's instance-identity signer: one key,
// one self-signed certificate, and identity documents signed with them. It
// imports nothing from boxid, so both boxid's own tests (package boxid) and
// boxid/boxidtest wrap it without an import cycle.
package signtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"testing"
	"time"
)

// Signer is one test's AWS.
type Signer struct {
	Key  *rsa.PrivateKey
	Cert *x509.Certificate
}

// New makes a fresh key and a certificate for it, valid for an hour either
// side of now.
func New(t testing.TB) *Signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &Signer{Key: key, Cert: cert}
}

// Sign returns an identity document for instance in account and region and
// its PKCS #1 v1.5 SHA-256 signature, the pair AWS's IMDS serves.
func (s *Signer) Sign(t testing.TB, account, region, instance string) (doc, sig []byte) {
	t.Helper()
	doc, err := json.Marshal(map[string]string{"accountId": account, "region": region, "instanceId": instance})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(doc)
	sig, err = rsa.SignPKCS1v15(rand.Reader, s.Key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return doc, sig
}
