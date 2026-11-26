package domains

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func importFixture(t *testing.T, host string, notAfter time.Time, b ImportBinding) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return EncodeImport(b, pkcs8, [][]byte{der})
}

func TestImportEntryRoundTrips(t *testing.T) {
	b := ImportBinding{Host: "shop.example.com", Account: "bes", App: "web", ClaimCreated: "2026-11-25T10:00:00Z"}
	raw := importFixture(t, "shop.example.com", time.Now().Add(30*24*time.Hour), b)
	got, cert, err := ParseImport(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got != b {
		t.Fatalf("binding = %+v, want %+v", got, b)
	}
	if !ImportUsable(got, cert, "shop.example.com", time.Now()) {
		t.Fatal("fresh import not usable")
	}
	if ImportUsable(got, cert, "other.example.com", time.Now()) {
		t.Fatal("import usable for another host")
	}
	if ImportUsable(got, cert, "shop.example.com", time.Now().Add(31*24*time.Hour)) {
		t.Fatal("expired import usable")
	}
}

func TestParseImportRefusesAnEntryWithoutItsBinding(t *testing.T) {
	b := ImportBinding{Host: "shop.example.com", Account: "bes", App: "web", ClaimCreated: "x"}
	raw := importFixture(t, "shop.example.com", time.Now().Add(time.Hour), b)
	// Drop the binding block: what is left is an ordinary autocert entry.
	if _, _, err := ParseImport(raw[len("-----BEGIN CARLOS IMPORT BINDING-----"):]); err == nil {
		t.Fatal("entry without a binding parsed")
	}
	if _, _, err := ParseImport(importFixture(t, "shop.example.com", time.Now().Add(time.Hour), ImportBinding{Host: "shop.example.com", Account: "bes"})); err == nil {
		t.Fatal("binding with missing headers parsed")
	}
}

func TestImportBindingMatchesOneClaimAcquisition(t *testing.T) {
	b := ImportBinding{Host: "shop.example.com", Account: "bes", App: "web", ClaimCreated: "t1"}
	live := Claim{Host: "shop.example.com", Account: "bes", App: "web", CreatedAt: "t1"}
	if !b.Matches(live) {
		t.Fatal("matching claim refused")
	}
	for name, c := range map[string]Claim{
		"other account": {Host: "shop.example.com", Account: "zzz", App: "web", CreatedAt: "t1"},
		"other app":     {Host: "shop.example.com", Account: "bes", App: "api", CreatedAt: "t1"},
		"re-attached":   {Host: "shop.example.com", Account: "bes", App: "web", CreatedAt: "t2"},
		"pending":       {Host: "shop.example.com", Account: "bes", App: "web", CreatedAt: "t1", Pending: true},
		"catch-all":     {Host: "shop.example.com", Account: "bes", App: "web", CreatedAt: "t1", Instances: true},
	} {
		if b.Matches(c) {
			t.Errorf("%s: matched", name)
		}
	}
}

func TestUsableImportedCertChecksFileAccountAndName(t *testing.T) {
	dir := t.TempDir()
	host := "shop.example.com"
	b := ImportBinding{Host: host, Account: "bes", App: "web", ClaimCreated: "t1"}
	if err := os.WriteFile(filepath.Join(dir, ImportName(host)), importFixture(t, host, time.Now().Add(48*time.Hour), b), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if !UsableImportedCert(dir, host, "bes", now) {
		t.Fatal("usable import refused")
	}
	if UsableImportedCert(dir, host, "zzz", now) {
		t.Fatal("import bound to another account accepted")
	}
	if UsableImportedCert(dir, "other.example.com", "bes", now) {
		t.Fatal("missing file accepted")
	}
	link := filepath.Join(dir, ImportName("link.example.com"))
	if err := os.Symlink(filepath.Join(dir, ImportName(host)), link); err != nil {
		t.Fatal(err)
	}
	if UsableImportedCert(dir, "link.example.com", "bes", now) {
		t.Fatal("symlink followed")
	}
}

func TestImportHost(t *testing.T) {
	if h, ok := ImportHost("shop.example.com+import"); !ok || h != "shop.example.com" {
		t.Fatalf("ImportHost = %q, %v", h, ok)
	}
	for _, n := range []string{"shop.example.com", "shop.example.com+rsa", "+import", "../x+import"} {
		if _, ok := ImportHost(n); ok {
			t.Errorf("%q accepted", n)
		}
	}
}
