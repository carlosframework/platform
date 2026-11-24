package domains

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A name that is not a hostname never becomes a path: nothing outside the
// cache directory is opened, whatever sits there.
func TestUsablePerHostCertRefusesNonHostNames(t *testing.T) {
	dir := t.TempDir()
	acme := filepath.Join(dir, "acme")
	if err := os.MkdirAll(acme, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"", "../secret", "a/b.example.com", ".", "..", "*.example.com", "Upper.Example.com"} {
		if UsablePerHostCert(acme, h, time.Now()) {
			t.Errorf("UsablePerHostCert(%q) = true", h)
		}
	}
	if UsablePerHostCert("", "billing.example.com", time.Now()) {
		t.Error("no cache directory must mean no certificate")
	}
}
