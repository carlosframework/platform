package domains

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeImportFile(t *testing.T, dir, host string, b ImportBinding) string {
	t.Helper()
	pkcs8, leaf := simMaterial(t)
	p := filepath.Join(dir, ImportName(host))
	if err := os.WriteFile(p, EncodeImport(b, pkcs8, [][]byte{leaf}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadImportedCert(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	b := ImportBinding{Host: simHost, Account: "acca", App: "web", ClaimCreated: "2026-11-20T10:00:00Z"}
	writeImportFile(t, dir, simHost, b)

	got, cert, ok := ReadImportedCert(dir, simHost, now)
	if !ok || got != b || cert == nil || cert.Leaf == nil {
		t.Fatalf("good entry: %+v %v %v", got, cert, ok)
	}
	if !UsableImportedCert(dir, simHost, "acca", now) || UsableImportedCert(dir, simHost, "accb", now) {
		t.Fatal("UsableImportedCert does not follow the binding's account")
	}
	if _, _, ok := ReadImportedCert(dir, simHost, now.Add(365*24*time.Hour)); ok {
		t.Fatal("an expired entry reads as usable")
	}

	// A symlink to a good entry is refused.
	link := filepath.Join(dir, ImportName("link.example.com"))
	if err := os.Symlink(filepath.Join(dir, ImportName(simHost)), link); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ReadImportedCert(dir, "link.example.com", now); ok {
		t.Fatal("a symlink was followed")
	}

	// Over 64 KiB is refused before it is parsed.
	big := filepath.Join(dir, ImportName("big.example.com"))
	if err := os.WriteFile(big, []byte(strings.Repeat("A", maxImportEntry+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ReadImportedCert(dir, "big.example.com", now); ok {
		t.Fatal("an oversized entry was read")
	}
}
